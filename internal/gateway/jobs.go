package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/404-nan/lovemachine/internal/scan"
)

// Job は「深く考えて」と「開発して」の受付票。
// 開発の票は queue → taken → done と動き、どの AI でも作業役として取れる。
type Job struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // think | dev
	From     string    `json:"from"`
	Title    string    `json:"title"`
	Request  string    `json:"request"`
	Status   string    `json:"status"` // queued | running | taken | done | failed
	Worker   string    `json:"worker,omitempty"`
	Result   string    `json:"result,omitempty"`
	Error    string    `json:"error,omitempty"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Deadline time.Time `json:"deadline,omitempty"`

	// Assignee と HermesPatrol は取り手を絞る。どちらも空/false の票は従来どおり誰でも取れる。
	// 絞った票（assignee=hermes かつ hermes_patrol=true）は同じ指定で検索する。本人の認証とは別。
	Assignee     string `json:"assignee,omitempty"`
	HermesPatrol bool   `json:"hermes_patrol,omitempty"`

	// LeaseToken は絞った票を取るたびに作る秘密。取った本人にだけ返し、
	// どの JSON 出力（/job、一覧、完了）にも出さない。保存は jobRecord が受け持つ。
	LeaseToken string `json:"-"`
}

// jobRecord はディスク上の形。LeaseToken だけをここで保存する。
type jobRecord struct {
	Job
	Lease string `json:"lease_token,omitempty"`
}

const routeHermes = "hermes"

// errForbidden は呼び出し元の資格では許されない操作。何も変更せずに断る（REST では 403）。
var errForbidden = errors.New("forbidden")

func forbidden(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errForbidden}, a...)...)
}

// routed は絞った票か。generic は従来の票か。どちらでもない票（片方だけ指定）は誰も取れない。
func (j *Job) routed() bool  { return j.Assignee == routeHermes && j.HermesPatrol }
func (j *Job) generic() bool { return j.Assignee == "" && !j.HermesPatrol }

// parseRoute は指定を検査する。両方省略か、hermes かつ patrol の2通りだけを認め、
// 他の組み合わせは全部断る。
func parseRoute(assignee *string, patrol *bool) (routed bool, err error) {
	switch {
	case assignee == nil && patrol == nil:
		return false, nil
	case assignee != nil && patrol != nil && *assignee == routeHermes && *patrol:
		return true, nil
	}
	return false, errors.New("use both assignee=\"hermes\" and hermes_patrol=true, or omit both")
}

var jobIDPattern = regexp.MustCompile(`^j-[0-9]{8}-[A-Za-z0-9_-]{10}$`)

const (
	maxRequestBytes = 32 << 10
	maxResultBytes  = 128 << 10
	thinkTimeout    = 20 * time.Minute
	maxThinking     = 2
	takenStale      = 6 * time.Hour
	thinkStale      = 30 * time.Minute
)

type jobStore struct {
	mu       sync.Mutex
	dir      string
	now      func() time.Time
	thinkCmd string
	running  int
	runCtx   context.Context
}

func newJobStore(stateDir, thinkCmd string, now func() time.Time) (*jobStore, error) {
	dir := filepath.Join(stateDir, "gateway-jobs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if thinkCmd != "" && !filepath.IsAbs(thinkCmd) {
		return nil, fmt.Errorf("think_command must be an absolute path")
	}
	return &jobStore{dir: dir, now: now, thinkCmd: thinkCmd, runCtx: context.Background()}, nil
}

func (s *jobStore) path(id string) string { return filepath.Join(s.dir, id+".json") }

func (s *jobStore) saveLocked(j *Job) error {
	j.Updated = s.now()
	raw, err := json.MarshalIndent(jobRecord{Job: *j, Lease: j.LeaseToken}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path(j.ID) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(j.ID))
}

func (s *jobStore) loadLocked(id string) (*Job, error) {
	if !jobIDPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid job id")
	}
	raw, err := os.ReadFile(s.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no such job %s", id)
		}
		return nil, err
	}
	var rec jobRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	j := rec.Job
	j.LeaseToken = rec.Lease
	return &j, nil
}

// cleanText は依頼文を検査する。秘密や指示の注入らしきものは受け付けない。
func cleanText(label, text string, limit int) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("%s is empty", label)
	}
	if len(text) > limit {
		return "", fmt.Errorf("%s is longer than %d bytes", label, limit)
	}
	res := scan.Scan(text)
	for _, f := range res.Findings {
		if f.Type == "secret" || f.Type == "pii" {
			return "", fmt.Errorf("%s contains %s/%s; send a safe reference instead", label, f.Type, f.Name)
		}
	}
	return text, nil
}

func (s *jobStore) newJob(kind, from, title, request string) (*Job, error) {
	req, err := cleanText("request", request, maxRequestBytes)
	if err != nil {
		return nil, err
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		title = firstLine(req, 60)
	}
	if len([]rune(title)) > 120 {
		title = string([]rune(title)[:120])
	}
	now := s.now()
	return &Job{
		ID:      "j-" + now.Format("20060102") + "-" + randomToken(8)[:10],
		Kind:    kind,
		From:    from,
		Title:   title,
		Request: req,
		Status:  "queued",
		Created: now,
	}, nil
}

func firstLine(s string, n int) string {
	line := strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	if r := []rune(line); len(r) > n {
		return string(r[:n]) + "…"
	}
	return line
}

// SubmitThink は裏のモデルに考えさせる票を作る。
// think_command があればここで走らせる。無ければ票を積み、
// `love gateway worker` などの作業役（強いモデルのある機械）が拾って答える。
func (s *jobStore) SubmitThink(from, question, extra string) (*Job, error) {
	body := question
	if strings.TrimSpace(extra) != "" {
		body = question + "\n\n---\n" + extra
	}
	j, err := s.newJob("think", from, "", body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.thinkCmd == "" {
		defer s.mu.Unlock()
		return j, s.saveLocked(j)
	}
	if s.running >= maxThinking {
		s.mu.Unlock()
		return nil, errors.New("two deep-thinking jobs are already running; try again after one finishes")
	}
	s.running++
	j.Status = "running"
	j.Deadline = s.now().Add(thinkTimeout)
	if err := s.saveLocked(j); err != nil {
		s.running--
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	go s.runThink(*j)
	return j, nil
}

func (s *jobStore) runThink(j Job) {
	ctx, cancel := context.WithTimeout(s.runCtx, thinkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.thinkCmd)
	cmd.Stdin = strings.NewReader(j.Request)
	var out, errb limitedBuffer
	out.limit, errb.limit = maxResultBytes, 4<<10
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	cur, err := s.loadLocked(j.ID)
	if err != nil {
		return
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		cur.Status, cur.Error = "failed", "timed out after 20 minutes"
	case runErr != nil:
		cur.Status, cur.Error = "failed", strings.TrimSpace("think command failed: "+runErr.Error()+" "+firstLine(errb.String(), 200))
	default:
		cur.Status, cur.Result = "done", strings.TrimSpace(out.String())
		if out.truncated {
			cur.Result += "\n\n[truncated]"
		}
	}
	_ = s.saveLocked(cur)
}

type limitedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.limit - b.Len(); room < len(p) {
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		b.truncated = true
		return n, nil
	}
	b.Buffer.Write(p)
	return n, nil
}

// SubmitDev は開発の依頼を受付箱に積む。実行はしない。
// assignee=hermes と hermes_patrol=true を両方付けると、絞った取り手だけが取れる票になる。
func (s *jobStore) SubmitDev(from, title, request string, assignee *string, patrol *bool) (*Job, error) {
	routed, err := parseRoute(assignee, patrol)
	if err != nil {
		return nil, err
	}
	j, err := s.newJob("dev", from, title, request)
	if err != nil {
		return nil, err
	}
	if routed {
		j.Assignee, j.HermesPatrol = routeHermes, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return j, s.saveLocked(j)
}

func (s *jobStore) Get(id string) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(id)
}

func (s *jobStore) listLocked() ([]*Job, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var jobs []*Job
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		j, err := s.loadLocked(strings.TrimSuffix(name, ".json"))
		if err != nil {
			continue
		}
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].Created.Before(jobs[b].Created) })
	return jobs, nil
}

// List は新しい順に最大 limit 件の票を返す。
func (s *jobStore) List(limit int) ([]*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	out := make([]*Job, 0, limit)
	for i := len(jobs) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, jobs[i])
	}
	return out, nil
}

// TakeNext は kind（dev か think）の一番古い票を worker に渡す。長く止まった票は取り直せる。
// 絞った取り手（assignee=hermes, hermes_patrol=true）は絞った dev 票だけ、
// 通常の取り手は絞っていない票だけを取る。この仕分けは lock の中で行う。
// 絞った票は取るたびに新しい LeaseToken を作り、期限（takenStale）ちょうどで取り直せる。
//
// hermes は検証済みの通信（専用 bearer）から来た真偽で、依頼の文面では決まらない。
// 専用の資格だけが絞った票を取り直せ、専用の資格は絞った票しか取れない。
func (s *jobStore) TakeNext(worker, kind string, assignee *string, patrol *bool, hermes bool) (*Job, error) {
	routed, err := parseRoute(assignee, patrol)
	if err != nil {
		return nil, err
	}
	if routed && !hermes {
		return nil, forbidden("routed jobs can be taken only with the dedicated hermes credential")
	}
	if hermes && !routed {
		return nil, forbidden("the hermes credential can take only routed jobs")
	}
	if kind == "" {
		kind = "dev"
	}
	if kind != "dev" && kind != "think" {
		return nil, fmt.Errorf("kind must be dev or think, not %q", kind)
	}
	if routed && kind != "dev" {
		return nil, fmt.Errorf("assignee=hermes with hermes_patrol=true takes only kind dev, not %q", kind)
	}
	stale := takenStale
	if kind == "think" {
		stale = thinkStale
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	now := s.now()
	for _, j := range jobs {
		if j.Kind != kind {
			continue
		}
		if routed != j.routed() || (!routed && !j.generic()) {
			continue
		}
		var takeable bool
		if routed {
			takeable = j.Status == "queued" || (j.Status == "taken" && leaseExpired(j, now))
		} else {
			takeable = j.Status == "queued" || (j.Status == "taken" && now.Sub(j.Updated) > stale)
		}
		if !takeable {
			continue
		}
		j.Status, j.Worker = "taken", worker
		if routed {
			j.LeaseToken = randomToken(32)
		}
		if err := s.saveLocked(j); err != nil {
			return nil, err
		}
		return j, nil
	}
	return nil, nil
}

// leaseExpired は絞った票の貸し出しが切れたか。取った時刻（Updated）から takenStale ちょうどで切れる。
func leaseExpired(j *Job, now time.Time) bool { return now.Sub(j.Updated) >= takenStale }

// Finish は作業役が結果を返す。取った本人だけが閉じられる。
// 絞った票は、今の貸し出しの leaseToken が合い、期限内のときだけ閉じられる。
// 絞った票は専用の資格（hermes）だけが閉じられ、その検査は lock の中で読んだ票そのものに対して行う。
// worker 名や生きた貸し出しを知っていても、通常の資格では閉じられない。専用の資格は通常票を閉じられない。
func (s *jobStore) Finish(id, worker, result string, failed bool, leaseToken string, hermes bool) (*Job, error) {
	res, err := cleanText("result", result, maxResultBytes)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.loadLocked(id)
	if err != nil {
		return nil, err
	}
	if hermes != j.routed() || (!hermes && !j.generic()) {
		if hermes {
			return nil, forbidden("the hermes credential can complete only routed jobs")
		}
		return nil, forbidden("routed jobs can be completed only with the dedicated hermes credential")
	}
	if j.Status != "taken" {
		return nil, fmt.Errorf("job %s is %s, not taken", id, j.Status)
	}
	if j.Worker != worker {
		return nil, fmt.Errorf("job %s was taken by another worker", id)
	}
	if j.routed() {
		if j.LeaseToken == "" || subtle.ConstantTimeCompare([]byte(j.LeaseToken), []byte(leaseToken)) != 1 {
			return nil, fmt.Errorf("job %s needs the lease_token from its current take", id)
		}
		if leaseExpired(j, s.now()) {
			return nil, fmt.Errorf("job %s lease expired; take it again", id)
		}
		j.LeaseToken = ""
	}
	if failed {
		j.Status, j.Error = "failed", res
	} else {
		j.Status, j.Result = "done", res
	}
	return j, s.saveLocked(j)
}

// Wait は票が終わるか wait が尽きるまで待つ。
func (s *jobStore) Wait(ctx context.Context, id string, wait time.Duration) (*Job, error) {
	deadline := time.Now().Add(wait)
	for {
		j, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		if j.Status == "done" || j.Status == "failed" || time.Now().After(deadline) {
			return j, nil
		}
		select {
		case <-ctx.Done():
			return j, nil
		case <-time.After(time.Second):
		}
	}
}
