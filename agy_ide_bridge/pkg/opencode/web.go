package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// The authenticated bridge is the only source of the address and password.
// Never use a caller-provided destination or start the CLI's separate background service.
func (m *Manager) handleWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := m.Ensure(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OpenCode is unavailable"})
		return
	}
	base, password := m.target()
	pair, ok := browserPair(r.Context(), base.String(), password)
	if !ok {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "OpenCode browser pairing is unavailable"})
		return
	}
	// Don't combine a code from one process with the address of its replacement.
	if current, key := m.target(); current.Host != base.Host || key != password || !m.Running() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "OpenCode restarted"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"origin": base.String(), "code": pair.Code, "expires_in": pair.ExpiresIn,
	})
}

type pairingCode struct {
	Code      string `json:"code"`
	ExpiresIn int    `json:"expires_in"`
}

var webClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// The public HTML shell can show a sign-in form. The API must require authentication.
func requiresAuthentication(ctx context.Context, origin string) bool {
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/info", nil)
	if err != nil {
		return false
	}
	res, err := webClient.Do(probe)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusUnauthorized
}

func browserPair(ctx context.Context, origin, password string) (pair pairingCode, ok bool) {
	if password == "" || !requiresAuthentication(ctx, origin) {
		return pair, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/pair", nil)
	if err != nil {
		return pair, false
	}
	req.SetBasicAuth("opencode", password)
	res, err := webClient.Do(req)
	if err != nil {
		return pair, false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&pair) != nil {
		return pair, false
	}
	return pair, pair.Code != "" && pair.ExpiresIn > 0 && pair.ExpiresIn <= 300
}
