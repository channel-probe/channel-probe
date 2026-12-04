package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/channel-probe/channel-probe/internal/store"
)

type created struct {
	Token string    `json:"token"`
	Item  tokenView `json:"item"`
}

type tokenList struct {
	Items []tokenView `json:"items"`
}

// issue creates a token through the API as the token of the file.
func (f *fixture) issue(t *testing.T, name string, role string, expiresAt int64) created {
	t.Helper()
	var got created
	body := `{"name":"` + name + `","role":"` + role + `","expires_at":` + itoa(expiresAt) + `}`
	if code, message := f.call(t, http.MethodPost, "/api/tokens", "board-token", body, &got); code != http.StatusOK {
		t.Fatalf("issue %s: status %d %s", name, code, message)
	}
	return got
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Every route of the API with the role it needs. A route missing here fails
// the test below, so a new route can not ship without a decision about who
// may call it.
var routeRoles = []struct {
	method, path, body string
	role               string
}{
	{http.MethodGet, "/api/me", "", store.RoleViewer},
	{http.MethodGet, "/api/board", "", store.RoleViewer},
	{http.MethodGet, "/api/runs", "", store.RoleViewer},
	{http.MethodGet, "/api/runs/r_missing", "", store.RoleViewer},
	{http.MethodPost, "/api/probe", `{"kind":"none"}`, store.RoleAdmin},
	{http.MethodGet, "/api/channels", "", store.RoleAdmin},
	{http.MethodPost, "/api/channels", `{}`, store.RoleAdmin},
	{http.MethodPost, "/api/channels/test", `{}`, store.RoleAdmin},
	{http.MethodPut, "/api/channels/missing", `{}`, store.RoleAdmin},
	{http.MethodDelete, "/api/channels/missing", "", store.RoleAdmin},
	{http.MethodGet, "/api/settings", "", store.RoleAdmin},
	{http.MethodPut, "/api/settings", `{}`, store.RoleAdmin},
	{http.MethodPost, "/api/settings/test-alert", `{}`, store.RoleAdmin},
	{http.MethodGet, "/api/tokens", "", store.RoleAdmin},
	{http.MethodPost, "/api/tokens", `{}`, store.RoleAdmin},
	{http.MethodDelete, "/api/tokens/tok_missing", "", store.RoleAdmin},
}

func TestEveryRouteNamesWhoMayCallIt(t *testing.T) {
	f := newFixture(t)
	viewer := f.issue(t, "wallboard", store.RoleViewer, 0).Token
	admin := f.issue(t, "ops", store.RoleAdmin, 0).Token

	// The route table and this list must cover the same routes.
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := strings.Count(string(source), "mux.Handle(\"GET /api/") + strings.Count(string(source), "mux.Handle(\"POST /api/") +
		strings.Count(string(source), "mux.Handle(\"PUT /api/") + strings.Count(string(source), "mux.Handle(\"DELETE /api/")
	if registered != len(routeRoles) {
		t.Fatalf("server.go registers %d API routes and this test knows %d; add the new route here with the role it needs", registered, len(routeRoles))
	}

	for _, route := range routeRoles {
		name := route.method + " " + route.path
		// Without a token, with a wrong one and with a made-up issued one:
		// 401 on every route, in the same words.
		for _, bad := range []string{"", "wrong", store.TokenPrefix + "not-a-real-token"} {
			code, message := f.call(t, route.method, route.path, bad, route.body, nil)
			if code != http.StatusUnauthorized || !strings.Contains(message, "missing, wrong, revoked or expired") {
				t.Errorf("%s with token %q: status %d %q, want 401", name, bad, code, message)
			}
		}
		// A viewer gets through on viewer routes and is told why not on
		// admin routes.
		code, message := f.call(t, route.method, route.path, viewer, route.body, nil)
		if route.role == store.RoleAdmin {
			if code != http.StatusForbidden || !strings.Contains(message, "admin token") {
				t.Errorf("%s as a viewer: status %d %q, want 403", name, code, message)
			}
		} else if code == http.StatusUnauthorized || code == http.StatusForbidden {
			t.Errorf("%s as a viewer: status %d, a viewer may call this", name, code)
		}
		// An issued admin token and the token of the file get through
		// everywhere; what the route then answers is its own business.
		for _, good := range []string{admin, "board-token"} {
			if code, _ := f.call(t, route.method, route.path, good, route.body, nil); code == http.StatusUnauthorized || code == http.StatusForbidden {
				t.Errorf("%s as an admin: status %d", name, code)
			}
		}
	}
}

func TestTokensAreIssuedListedAndRevoked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// The token of the file is who is signed in at first.
	var me meView
	f.call(t, http.MethodGet, "/api/me", "board-token", "", &me)
	if me.Name != "config" || me.Role != store.RoleAdmin || !me.Root || me.TokenID != "" {
		t.Fatalf("the token of the file: %+v", me)
	}

	// A new token is checked before it is issued.
	past := itoa(time.Now().Unix() - 60)
	for name, body := range map[string]string{
		"no name":   `{"role":"viewer"}`,
		"blank":     `{"name":"   ","role":"viewer"}`,
		"long name": `{"name":"` + strings.Repeat("x", 65) + `","role":"viewer"}`,
		"no role":   `{"name":"a"}`,
		"bad role":  `{"name":"a","role":"owner"}`,
		"past":      `{"name":"a","role":"viewer","expires_at":` + past + `}`,
		"not json":  `{`,
	} {
		if code, message := f.call(t, http.MethodPost, "/api/tokens", "board-token", body, nil); code != http.StatusBadRequest || message == "" {
			t.Errorf("%s: status %d %q", name, code, message)
		}
	}

	// The token is shown once, when it is issued.
	viewer := f.issue(t, "办公室大屏", store.RoleViewer, 0)
	if !strings.HasPrefix(viewer.Token, store.TokenPrefix) || len(viewer.Token) < 40 {
		t.Fatalf("issued token: %q", viewer.Token)
	}
	item := viewer.Item
	if item.Name != "办公室大屏" || item.Role != store.RoleViewer || item.State != "active" || item.CreatedBy != "config" ||
		item.ExpiresAt != 0 || item.LastUsedAt != 0 || !strings.HasPrefix(item.ID, "tok_") {
		t.Fatalf("issued item: %+v", item)
	}
	if !strings.HasPrefix(item.Hint, viewer.Token[:7]) || !strings.HasSuffix(item.Hint, viewer.Token[len(viewer.Token)-4:]) || strings.Contains(item.Hint, viewer.Token[8:len(viewer.Token)-5]) {
		t.Errorf("the hint shows the ends only: %q for %q", item.Hint, viewer.Token)
	}
	admin := f.issue(t, "ops", store.RoleAdmin, time.Now().Unix()+3600)
	if admin.Token == viewer.Token || admin.Item.ExpiresAt == 0 {
		t.Fatalf("second token: %+v", admin.Item)
	}

	// It is not stored, and the list does not return it.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/tokens", nil)
	request.Header.Set("Authorization", "Bearer board-token")
	f.handler.ServeHTTP(recorder, request)
	if strings.Contains(recorder.Body.String(), viewer.Token) || strings.Contains(recorder.Body.String(), admin.Token) || strings.Contains(recorder.Body.String(), "\"hash\"") {
		t.Fatal("the token list holds a token or its hash")
	}
	raw, err := os.ReadFile(f.cfg.Database.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{f.cfg.Database.Path + "-wal"} {
		if more, err := os.ReadFile(path); err == nil {
			raw = append(raw, more...)
		}
	}
	if strings.Contains(string(raw), viewer.Token) || strings.Contains(string(raw), admin.Token) {
		t.Fatal("the database holds an issued token in clear text")
	}

	// A signed-in issued token says who it is, and using it is noted.
	f.call(t, http.MethodGet, "/api/me", viewer.Token, "", &me)
	if me.Name != "办公室大屏" || me.Role != store.RoleViewer || me.Root || me.TokenID != item.ID {
		t.Fatalf("the viewer token: %+v", me)
	}
	var list tokenList
	f.call(t, http.MethodGet, "/api/tokens", admin.Token, "", &list)
	if len(list.Items) != 2 {
		t.Fatalf("listed tokens: %d", len(list.Items))
	}
	byID := map[string]tokenView{}
	for _, entry := range list.Items {
		byID[entry.ID] = entry
	}
	if byID[item.ID].LastUsedAt == 0 || byID[item.ID].Current {
		t.Errorf("the viewer token was used and is not the one listing: %+v", byID[item.ID])
	}
	if !byID[admin.Item.ID].Current || byID[admin.Item.ID].LastUsedAt == 0 {
		t.Errorf("the admin token is the one listing: %+v", byID[admin.Item.ID])
	}
	// A token issued by an issued token names it.
	var byOps created
	f.call(t, http.MethodPost, "/api/tokens", admin.Token, `{"name":"report","role":"viewer"}`, &byOps)
	if byOps.Item.CreatedBy != "ops" {
		t.Errorf("created by: %q", byOps.Item.CreatedBy)
	}

	// Revoking takes effect at once, and the record stays.
	if code, message := f.call(t, http.MethodDelete, "/api/tokens/"+admin.Item.ID, admin.Token, "", nil); code != http.StatusConflict || !strings.Contains(message, "signed in with") {
		t.Fatalf("revoking the token in use: status %d %q", code, message)
	}
	if code, _ := f.call(t, http.MethodDelete, "/api/tokens/"+item.ID, admin.Token, "", nil); code != http.StatusOK {
		t.Fatalf("revoke: status %d", code)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/board", viewer.Token, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("a revoked token must stop working at once: status %d", code)
	}
	f.call(t, http.MethodGet, "/api/tokens", "board-token", "", &list)
	revoked := tokenView{}
	for _, entry := range list.Items {
		if entry.ID == item.ID {
			revoked = entry
		}
	}
	if len(list.Items) != 3 || revoked.State != "revoked" || revoked.RevokedAt == 0 || revoked.Name != "办公室大屏" {
		t.Fatalf("a revoked token stays in the list: %+v", revoked)
	}
	first := revoked.RevokedAt
	// Revoking twice keeps the first time; an unknown id is 404.
	if code, _ := f.call(t, http.MethodDelete, "/api/tokens/"+item.ID, "board-token", "", nil); code != http.StatusOK {
		t.Errorf("revoking twice: status %d", code)
	}
	if again, _ := f.store.FindToken(ctx, viewer.Token); again.RevokedAt != first {
		t.Errorf("revoking twice changed the time: %d then %d", first, again.RevokedAt)
	}
	if code, _ := f.call(t, http.MethodDelete, "/api/tokens/tok_missing", "board-token", "", nil); code != http.StatusNotFound {
		t.Errorf("revoking an unknown token: status %d", code)
	}
	// The token of the file can revoke an issued admin token, and can not be
	// revoked itself: it has no id.
	if code, _ := f.call(t, http.MethodDelete, "/api/tokens/"+admin.Item.ID, "board-token", "", nil); code != http.StatusOK {
		t.Fatalf("the token of the file revokes an admin token: status %d", code)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/tokens", admin.Token, "", nil); code != http.StatusUnauthorized {
		t.Fatalf("the revoked admin token: status %d", code)
	}
	if code, _ := f.call(t, http.MethodGet, "/api/tokens", "board-token", "", nil); code != http.StatusOK {
		t.Fatalf("the token of the file keeps working: status %d", code)
	}
}

func TestATokenStopsWorkingWhenItExpires(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// Issued with an expiry an hour away, then moved into the past in the
	// store: the API refuses an expiry that is not in the future.
	token := f.issue(t, "contractor", store.RoleAdmin, time.Now().Unix()+3600)
	if code, _ := f.call(t, http.MethodGet, "/api/settings", token.Token, "", nil); code != http.StatusOK {
		t.Fatalf("before the expiry: status %d", code)
	}
	if err := f.store.SetTokenExpiry(ctx, token.Item.ID, time.Now().Unix()-1); err != nil {
		t.Fatal(err)
	}
	if code, message := f.call(t, http.MethodGet, "/api/settings", token.Token, "", nil); code != http.StatusUnauthorized || !strings.Contains(message, "expired") {
		t.Fatalf("after the expiry: status %d %q", code, message)
	}
	var list tokenList
	f.call(t, http.MethodGet, "/api/tokens", "board-token", "", &list)
	if len(list.Items) != 1 || list.Items[0].State != "expired" || list.Items[0].RevokedAt != 0 {
		t.Fatalf("an expired token shows as expired, not revoked: %+v", list.Items)
	}
}

func TestIssuedTokensSurviveARestart(t *testing.T) {
	f := newFixture(t)
	token := f.issue(t, "ops", store.RoleAdmin, 0)
	path := f.cfg.Database.Path
	f.store.Close()

	again, err := store.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	found, err := again.FindToken(context.Background(), token.Token)
	if err != nil || found.ID != token.Item.ID || found.Role != store.RoleAdmin || !found.Usable(time.Now().Unix()) {
		t.Fatalf("after a restart: %+v %v", found, err)
	}
	// Tokens are hashed, not encrypted: they do not depend on the
	// encryption key, unlike channel keys.
	again.Close()
	other, err := store.Open(path, "another secret")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if found, err := other.FindToken(context.Background(), token.Token); err != nil || found.ID != token.Item.ID {
		t.Fatalf("with another encryption key: %+v %v", found, err)
	}
}
