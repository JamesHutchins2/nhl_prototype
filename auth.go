// Login: HTTP Basic, one user per page (caller or trader). After a good Basic login the browser also gets a cookie,
// because iOS home-screen apps are unreliable with Basic auth. See ARCHITECTURE.md, "Auth".
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
)

const cookieMaxAge = 34560000 // 400 days, in seconds

// account is the login for one role, "caller" or "trader".
type account struct {
	role, user, password string
	cookieName           string // a_caller / a_trader
	cookieValue          string // HMAC of the role and user, keyed by the password: changing the password logs everyone out
}

func newAccount(role, user, password string) account {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte(role + ":" + user))
	return account{role: role, user: user, password: password,
		cookieName: "a_" + role, cookieValue: hex.EncodeToString(mac.Sum(nil))}
}

func sameString(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// isAuthorized reports whether the request carries this account's cookie or Basic credentials.
// A good Basic login also sets the cookie.
func (a account) isAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if cookie, err := r.Cookie(a.cookieName); err == nil && sameString(cookie.Value, a.cookieValue) {
		return true
	}
	user, password, ok := r.BasicAuth()
	if !ok || !(sameString(user, a.user) && sameString(password, a.password)) {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name: a.cookieName, Value: a.cookieValue, Path: "/", MaxAge: cookieMaxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	return true
}

// requireLogin wraps a handler so it only runs for this account; anyone else gets a 401 asking for Basic auth.
func (a account) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.isAuthorized(w, r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+a.role+`", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
