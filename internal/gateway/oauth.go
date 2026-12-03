package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// oauthStore は持ち主ひとりのための最小の OAuth 2.1 認可サーバ。
// DCR（RFC 7591）＋ PKCE S256 ＋ 回転する refresh token。
// token は sha256 だけを保存し、平文は発行時に一度返すだけ。
type oauthStore struct {
	mu         sync.Mutex
	path       string
	passphrase []byte
	now        func() time.Time

	data oauthData

	codes    map[string]authCode // 短命なので保存しない
	failures []time.Time
}

type oauthData struct {
	Clients map[string]oauthClient `json:"clients"`
	Tokens  map[string]oauthToken  `json:"tokens"` // key: sha256(token)
}

type oauthClient struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirect_uris"`
	Created      time.Time `json:"created"`
}

type oauthToken struct {
	Kind     string    `json:"kind"` // access | refresh
	ClientID string    `json:"client_id"`
	Expires  time.Time `json:"expires"`
}

type authCode struct {
	ClientID    string
	RedirectURI string
	Challenge   string
	Expires     time.Time
}

const (
	accessTTL      = time.Hour
	refreshTTL     = 30 * 24 * time.Hour
	codeTTL        = 5 * time.Minute
	maxClients     = 64
	failWindow     = 15 * time.Minute
	maxFailures    = 5
	minPassphrase  = 12
	oauthStateFile = "gateway-oauth.json"
)

var errLockedOut = errors.New("too many wrong passphrases; wait 15 minutes")

func newOAuthStore(stateDir, passphrase string, now func() time.Time) (*oauthStore, error) {
	if len([]rune(passphrase)) < minPassphrase {
		return nil, fmt.Errorf("owner_passphrase must be at least %d characters", minPassphrase)
	}
	s := &oauthStore{
		path:       filepath.Join(stateDir, oauthStateFile),
		passphrase: []byte(passphrase),
		now:        now,
		codes:      map[string]authCode{},
		data:       oauthData{Clients: map[string]oauthClient{}, Tokens: map[string]oauthToken{}},
	}
	raw, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("read %s: %w", oauthStateFile, err)
		}
		if s.data.Clients == nil {
			s.data.Clients = map[string]oauthClient{}
		}
		if s.data.Tokens == nil {
			s.data.Tokens = map[string]oauthToken{}
		}
	case os.IsNotExist(err):
	default:
		return nil, err
	}
	return s, nil
}

func (s *oauthStore) saveLocked() error {
	now := s.now()
	for k, t := range s.data.Tokens {
		if now.After(t.Expires) {
			delete(s.data.Tokens, k)
		}
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// validRedirect は https か、ループバックの http だけを通す。
func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// redirectMatches は登録済みの URI と照合する。ループバックは port を無視する（RFC 8252 7.3）。
func redirectMatches(registered []string, got string) bool {
	gu, err := url.Parse(got)
	if err != nil {
		return false
	}
	for _, r := range registered {
		if r == got {
			return true
		}
		ru, err := url.Parse(r)
		if err != nil || ru.Scheme != "http" || gu.Scheme != "http" {
			continue
		}
		if ru.Hostname() == gu.Hostname() && ru.Path == gu.Path && validRedirect(got) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, code int, kind, desc string) {
	writeJSON(w, code, map[string]string{"error": kind, "error_description": desc})
}

func (s *oauthStore) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "bad json")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 8 {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "1 to 8 redirect_uris required")
		return
	}
	for _, u := range in.RedirectURIs {
		if !validRedirect(u) {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri must be https or loopback http")
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "unnamed client"
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.data.Clients) >= maxClients {
		// いちばん古い登録を消して場所を空ける
		var oldest string
		for id, c := range s.data.Clients {
			if oldest == "" || c.Created.Before(s.data.Clients[oldest].Created) {
				oldest = id
			}
		}
		delete(s.data.Clients, oldest)
	}
	c := oauthClient{ID: "love-" + randomToken(12), Name: name, RedirectURIs: in.RedirectURIs, Created: s.now()}
	s.data.Clients[c.ID] = c
	if err := s.saveLocked(); err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "could not save client")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  c.ID,
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

var consentPage = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>love につなぐ</title>
<style>body{font-family:system-ui,sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem;line-height:1.6}
input,button{font-size:1rem;padding:.6rem;width:100%;box-sizing:border-box;margin:.4rem 0}
.box{border:1px solid #8884;border-radius:.6rem;padding:1rem}.err{color:#c33}</style></head>
<body><div class="box">
<h1>love につなぐ</h1>
<p><b>{{.Name}}</b> が love（記憶・台帳・仕事）を使えるようになります。</p>
<p>戻り先: <code>{{.Host}}</code></p>
{{if .Err}}<p class="err">{{.Err}}</p>{{end}}
<form method="post" action="authorize">
{{range $k, $v := .Params}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<label>合言葉<input type="password" name="passphrase" autocomplete="current-password" required></label>
<button type="submit">つなぐ</button>
</form></div></body></html>`))

func (s *oauthStore) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	q := r.Form
	clientID := q.Get("client_id")
	redirect := q.Get("redirect_uri")
	s.mu.Lock()
	client, ok := s.data.Clients[clientID]
	s.mu.Unlock()
	if !ok || !redirectMatches(client.RedirectURIs, redirect) {
		// 戻り先を信用できないので、戻さずにここで止める
		http.Error(w, "unknown client or redirect_uri", http.StatusBadRequest)
		return
	}
	back := func(params url.Values) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		for k, vs := range params {
			for _, x := range vs {
				v.Add(k, x)
			}
		}
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	if q.Get("response_type") != "code" {
		back(url.Values{"error": {"unsupported_response_type"}})
		return
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) < 43 {
		back(url.Values{"error": {"invalid_request"}, "error_description": {"PKCE S256 is required"}})
		return
	}
	params := map[string]string{}
	for _, k := range []string{"response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "scope", "resource"} {
		if v := q.Get(k); v != "" {
			params[k] = v
		}
	}
	ru, _ := url.Parse(redirect)
	view := struct {
		Name, Host, Err string
		Params          map[string]string
	}{Name: client.Name, Host: ru.Host, Params: params}

	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = consentPage.Execute(w, view)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.checkPassphrase(q.Get("passphrase")); err != nil {
		view.Err = "合言葉が違います。"
		if errors.Is(err, errLockedOut) {
			view.Err = "間違いが続いたので15分止めています。"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = consentPage.Execute(w, view)
		return
	}
	code := randomToken(32)
	s.mu.Lock()
	for k, c := range s.codes {
		if s.now().After(c.Expires) {
			delete(s.codes, k)
		}
	}
	s.codes[hashToken(code)] = authCode{ClientID: clientID, RedirectURI: redirect, Challenge: q.Get("code_challenge"), Expires: s.now().Add(codeTTL)}
	s.mu.Unlock()
	back(url.Values{"code": {code}})
}

func (s *oauthStore) checkPassphrase(got string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	kept := s.failures[:0]
	for _, t := range s.failures {
		if now.Sub(t) < failWindow {
			kept = append(kept, t)
		}
	}
	s.failures = kept
	if len(s.failures) >= maxFailures {
		return errLockedOut
	}
	want := sha256.Sum256(s.passphrase)
	have := sha256.Sum256([]byte(got))
	if subtle.ConstantTimeCompare(want[:], have[:]) != 1 {
		s.failures = append(s.failures, now)
		return errors.New("wrong passphrase")
	}
	return nil
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

func (s *oauthStore) issueLocked(clientID string) (access, refresh string) {
	now := s.now()
	access = randomToken(32)
	refresh = randomToken(32)
	s.data.Tokens[hashToken(access)] = oauthToken{Kind: "access", ClientID: clientID, Expires: now.Add(accessTTL)}
	s.data.Tokens[hashToken(refresh)] = oauthToken{Kind: "refresh", ClientID: clientID, Expires: now.Add(refreshTTL)}
	return access, refresh
}

func (s *oauthStore) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()
	var clientID string
	switch f.Get("grant_type") {
	case "authorization_code":
		key := hashToken(f.Get("code"))
		c, ok := s.codes[key]
		delete(s.codes, key) // 一回きり
		if !ok || s.now().After(c.Expires) || c.ClientID != f.Get("client_id") || c.RedirectURI != f.Get("redirect_uri") || !pkceOK(f.Get("code_verifier"), c.Challenge) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "code is invalid, expired, or does not match")
			return
		}
		clientID = c.ClientID
	case "refresh_token":
		key := hashToken(f.Get("refresh_token"))
		t, ok := s.data.Tokens[key]
		if !ok || t.Kind != "refresh" || s.now().After(t.Expires) || (f.Get("client_id") != "" && f.Get("client_id") != t.ClientID) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "refresh token is invalid or expired")
			return
		}
		delete(s.data.Tokens, key) // 回転
		clientID = t.ClientID
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}
	if _, ok := s.data.Clients[clientID]; !ok {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "client no longer registered")
		return
	}
	access, refresh := s.issueLocked(clientID)
	if err := s.saveLocked(); err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "could not save token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         "love",
	})
}

// lookupAccess は access token から client 名を引く。
func (s *oauthStore) lookupAccess(token string) (clientName string, expires time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, found := s.data.Tokens[hashToken(token)]
	if !found || t.Kind != "access" || s.now().After(t.Expires) {
		return "", time.Time{}, false
	}
	c, found := s.data.Clients[t.ClientID]
	if !found {
		return "", time.Time{}, false
	}
	return c.Name, t.Expires, true
}
