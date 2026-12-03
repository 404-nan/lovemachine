package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// WorkerOptions は「いる時だけ手伝う」作業役の設定。
// 24時間動く gateway（例：本番機）は重い処理をせず票を積むだけにし、
// 強いモデルのある機械（例：持ち運ぶ開発機）が起きている間だけ票を拾って答える。
type WorkerOptions struct {
	URL          string // gateway の根（https、または loopback の http）
	Token        string
	Name         string
	ThinkCommand string // 質問を stdin で受け、答えを stdout に出す
	Interval     time.Duration
	Once         bool
	Client       *http.Client
	Log          io.Writer
}

// CheckWorkerURL は鍵を平文で流さないため、https か loopback の http だけを許す。
func CheckWorkerURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("worker url %q is not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return u, nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return u, nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return u, nil
		}
		return nil, fmt.Errorf("worker url must be https, or http on loopback (e.g. through an ssh tunnel); got %q", raw)
	default:
		return nil, fmt.Errorf("worker url must be https or http, got %q", raw)
	}
}

type worker struct {
	opts WorkerOptions
	base *url.URL
}

func (w *worker) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.base.String()+"/api"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.opts.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.opts.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResultBytes+64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %s", path, resp.Status, firstLine(string(data), 200))
	}
	return json.Unmarshal(data, out)
}

func (w *worker) think(ctx context.Context, request string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, thinkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.opts.ThinkCommand)
	cmd.Stdin = strings.NewReader(request)
	var out, errb limitedBuffer
	out.limit, errb.limit = maxResultBytes-64, 4<<10
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return "timed out after 20 minutes", true
	case err != nil:
		return strings.TrimSpace("think command failed: " + err.Error() + " " + firstLine(errb.String(), 200)), true
	}
	res := strings.TrimSpace(out.String())
	if out.truncated {
		res += "\n\n[truncated]"
	}
	if res == "" {
		return "think command returned nothing", true
	}
	return res, false
}

// step は票を1枚拾って答える。拾えたら true。
func (w *worker) step(ctx context.Context) (bool, error) {
	var got jobOut
	if err := w.post(ctx, "/work/next", workNextIn{Worker: w.opts.Name, Kind: "think"}, &got); err != nil {
		return false, err
	}
	if got.Job == nil {
		return false, nil
	}
	j := got.Job
	fmt.Fprintf(w.opts.Log, "worker: thinking on %s\n", j.ID)
	result, failed := w.think(ctx, j.Request)
	var done jobOut
	if err := w.post(ctx, "/work/done", workDoneIn{ID: j.ID, Worker: w.opts.Name, Result: result, Failed: failed}, &done); err != nil {
		return true, err
	}
	fmt.Fprintf(w.opts.Log, "worker: %s %s\n", j.ID, map[bool]string{true: "failed", false: "done"}[failed])
	return true, nil
}

// RunWorker は ctx が終わるまで考える票を拾い続ける。
func RunWorker(ctx context.Context, opts WorkerOptions) error {
	base, err := CheckWorkerURL(opts.URL)
	if err != nil {
		return err
	}
	if len(opts.Token) < 32 {
		return errors.New("worker token must be at least 32 characters")
	}
	if !filepath.IsAbs(opts.ThinkCommand) {
		return errors.New("think command must be an absolute path")
	}
	if strings.TrimSpace(opts.Name) == "" {
		opts.Name, _ = os.Hostname()
	}
	if opts.Interval <= 0 {
		opts.Interval = 15 * time.Second
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 60 * time.Second}
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	w := &worker{opts: opts, base: base}
	wait := opts.Interval
	for {
		took, err := w.step(ctx)
		if opts.Once {
			return err
		}
		switch {
		case err != nil:
			fmt.Fprintf(opts.Log, "worker: %v\n", err)
			wait *= 2
			if wait > 2*time.Minute {
				wait = 2 * time.Minute
			}
		case took:
			wait = 0
		default:
			wait = opts.Interval
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
		} else if ctx.Err() != nil {
			return nil
		}
	}
}

func runWorker(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("gateway worker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	u := fs.String("url", "", "gateway root URL (https, or http on loopback)")
	tokenEnv := fs.String("token-env", "LOVE_GATEWAY_TOKEN", "environment variable holding the gateway token")
	name := fs.String("name", "", "worker name (default: hostname)")
	think := fs.String("think-command", "", "absolute path of the command that answers a question on stdin")
	interval := fs.Duration("interval", 15*time.Second, "how often to look for work when idle")
	once := fs.Bool("once", false, "take at most one job and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := RunWorker(ctx, WorkerOptions{
		URL: *u, Token: os.Getenv(*tokenEnv), Name: *name, ThinkCommand: *think,
		Interval: *interval, Once: *once, Log: stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "gateway worker: %v\n", err)
		return 1
	}
	return 0
}
