package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/channel-probe/channel-probe/internal/store"
)

// maxTokens bounds how many tokens can be issued, revoked ones included, so
// a leaked admin token can not fill the database.
const maxTokens = 200

// meView says who is signed in, so the page shows what the token may do.
type meView struct {
	Name string `json:"name"`
	Role string `json:"role"`
	// Root says the token is the one of the configuration file.
	Root bool `json:"root"`
	// TokenID is the id of an issued token, empty for the token of the file.
	TokenID string `json:"token_id"`
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	who := identityOf(r)
	ok(w, meView{Name: who.Name, Role: who.Role, Root: who.Root, TokenID: who.ID})
}

// tokenView is an issued token in the API. State is "active", "revoked" or
// "expired", worked out when the list is read.
type tokenView struct {
	store.Token
	State string `json:"state"`
	// Current says this is the token the request was made with.
	Current bool `json:"current"`
}

func viewOfToken(token store.Token, now int64, currentID string) tokenView {
	state := "active"
	switch {
	case token.RevokedAt != 0:
		state = "revoked"
	case token.ExpiresAt != 0 && now >= token.ExpiresAt:
		state = "expired"
	}
	return tokenView{Token: token, State: state, Current: token.ID == currentID}
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.ListTokens(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	now, current := time.Now().Unix(), identityOf(r).ID
	views := make([]tokenView, 0, len(tokens))
	for _, token := range tokens {
		views = append(views, viewOfToken(token, now, current))
	}
	ok(w, map[string]any{"items": views})
}

// createToken issues a token. The answer is the only place the token itself
// appears: it is stored as a hash and can not be shown again.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
		Role string `json:"role"`
		// ExpiresAt is a Unix time, or 0 for a token that does not expire.
		ExpiresAt int64 `json:"expires_at"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &input) != nil {
		fail(w, http.StatusBadRequest, "the request body is not valid JSON in UTF-8")
		return
	}
	name := strings.TrimSpace(input.Name)
	now := time.Now().Unix()
	switch {
	case name == "":
		fail(w, http.StatusBadRequest, "name is required, so the token can be told from the others later")
		return
	case utf8.RuneCountInString(name) > 64:
		fail(w, http.StatusBadRequest, "name is at most 64 characters")
		return
	case input.Role != store.RoleViewer && input.Role != store.RoleAdmin:
		fail(w, http.StatusBadRequest, "role must be viewer or admin")
		return
	case input.ExpiresAt != 0 && input.ExpiresAt <= now:
		fail(w, http.StatusBadRequest, "expires_at must be in the future, or 0 for a token that does not expire")
		return
	}
	existing, err := s.store.ListTokens(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	if len(existing) >= maxTokens {
		fail(w, http.StatusConflict, "the limit of issued tokens is reached")
		return
	}
	token, plain, err := s.store.CreateToken(r.Context(), name, input.Role, identityOf(r).Name, input.ExpiresAt)
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, map[string]any{"token": plain, "item": viewOfToken(token, now, "")})
}

// revokeToken makes an issued token unusable at once. The record stays, so
// the list still shows what was issued and when it was revoked.
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// Revoking the token in use would sign the person out in the middle of
	// what they are doing; another admin token has to do it.
	if who := identityOf(r); who.ID != "" && who.ID == id {
		fail(w, http.StatusConflict, "this is the token you are signed in with; revoke it with another admin token")
		return
	}
	err := s.store.RevokeToken(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "no such token")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	ok(w, map[string]bool{"revoked": true})
}
