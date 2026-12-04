package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/channel-probe/channel-probe/internal/store"
)

// rootName names the access token of the configuration file wherever a token
// is named: as who is signed in, and as who issued another token.
const rootName = "config"

// identity is who a request comes from.
type identity struct {
	// ID is the id of an issued token, or empty for the token of the file.
	ID   string
	Name string
	Role string
	// Root says the request carries the token of the configuration file. It
	// is always an admin and can not be revoked on the page.
	Root bool
}

type identityKey struct{}

// identityOf returns who a request comes from; the handler ran behind
// require, so there always is one.
func identityOf(r *http.Request) identity {
	who, _ := r.Context().Value(identityKey{}).(identity)
	return who
}

// identify works out who presents a token. ok is false when the token is
// missing, unknown, revoked or expired; the caller answers 401 the same way
// for each, so a response does not say which.
func (s *Server) identify(r *http.Request) (who identity, ok bool, err error) {
	header, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	presented := strings.TrimSpace(header)
	if !found || presented == "" {
		return identity{}, false, nil
	}
	// The token of the file is compared in constant time. It is checked
	// first and without the database, so the owner still gets in when the
	// token table can not be read.
	if subtle.ConstantTimeCompare([]byte(presented), []byte(s.cfg.Server.AccessToken)) == 1 {
		return identity{Name: rootName, Role: store.RoleAdmin, Root: true}, true, nil
	}
	token, err := s.store.FindToken(r.Context(), presented)
	if errors.Is(err, store.ErrNotFound) {
		return identity{}, false, nil
	}
	if err != nil {
		return identity{}, false, err
	}
	now := time.Now().Unix()
	if !token.Usable(now) {
		return identity{}, false, nil
	}
	// A failed note of the last use must not fail the request.
	_ = s.store.TouchToken(r.Context(), token.ID, now)
	return identity{ID: token.ID, Name: token.Name, Role: token.Role}, true, nil
}

// require lets a request through when it carries a usable token of at least
// the given role. A viewer token on an admin route gets 403, which says the
// token is fine and the route is not for it.
func (s *Server) require(role string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, ok, err := s.identify(r)
		if err != nil {
			internal(w, err)
			return
		}
		if !ok {
			fail(w, http.StatusUnauthorized, "the access token is missing, wrong, revoked or expired")
			return
		}
		if role == store.RoleAdmin && who.Role != store.RoleAdmin {
			fail(w, http.StatusForbidden, "this needs an admin token; the token you use can only read the board")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), identityKey{}, who)))
	})
}

// viewer and admin name the role a route needs, so the route table reads as
// a list of who may do what.
func (s *Server) viewer(next http.HandlerFunc) http.Handler {
	return s.require(store.RoleViewer, next)
}

func (s *Server) admin(next http.HandlerFunc) http.Handler {
	return s.require(store.RoleAdmin, next)
}
