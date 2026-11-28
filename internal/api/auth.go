package api

import (
	"errors"
	"net/http"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

func (s *Server) sessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("POST /api/setup", s.setup)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/login/two-factor", s.loginTwoFactor)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/password-reset", s.requestPasswordReset)
	mux.HandleFunc("POST /api/password-reset/confirm", s.resetPassword)
}

func (s *Server) accountRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /api/account/password", s.changePassword)
	mux.HandleFunc("PUT /api/account/email", s.setOwnEmail)
	mux.HandleFunc("POST /api/account/logout-everywhere", s.logoutEverywhere)
	mux.HandleFunc("GET /api/account/two-factor", s.twoFactorStatus)
	mux.HandleFunc("POST /api/account/two-factor/setup", s.startTwoFactor)
	mux.HandleFunc("POST /api/account/two-factor/enable", s.enableTwoFactor)
	mux.HandleFunc("POST /api/account/two-factor/disable", s.disableTwoFactor)
	mux.HandleFunc("POST /api/account/two-factor/backup-codes", s.newBackupCodes)
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	setup, err := s.Panel.SetupRequired(r.Context())
	if err != nil {
		writeFailure(w, err)
		return
	}
	complete, err := s.Panel.SetupComplete(r.Context())
	if err != nil {
		writeFailure(w, err)
		return
	}
	body := struct {
		SetupRequired bool        `json:"setup_required"`
		SetupComplete bool        `json:"setup_complete"`
		User          *panel.User `json:"user"`
		Via           *string     `json:"via"`
		// PasswordReset: a forgotten password can be reset by e-mail.
		PasswordReset bool `json:"password_reset"`
	}{SetupRequired: setup, SetupComplete: complete, PasswordReset: s.Panel.PasswordResetAvailable(r.Context())}
	if a := actorOf(r); a.Via != "" {
		u, err := s.Panel.Me(r.Context(), a)
		if err != nil {
			writeFailure(w, err)
			return
		}
		body.User, body.Via = &u, &a.Via
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code     string `json:"setup_code"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body, `{"setup_code": "…", "name": "…", "password": "…"}`) {
		return
	}
	u, secret, err := s.Panel.Setup(r.Context(), body.Code, credentials(r, body.Name, body.Password))
	if err != nil {
		writeFailure(w, err)
		return
	}
	setSessionCookie(w, r, secret)
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body, `{"name": "…", "password": "…"}`) {
		return
	}
	u, secret, err := s.Panel.Login(r.Context(), credentials(r, body.Name, body.Password))
	var step *panel.TwoFactorRequired
	if errors.As(err, &step) {
		// No session yet: the waiting sign-in is kept in a short-lived
		// cookie the page cannot read, for POST /api/login/two-factor.
		setPendingCookie(w, r, step.Pending, step.TTL)
		writeErrorCode(w, http.StatusAccepted, step.Error(), panel.CodeTwoFactorRequired)
		return
	}
	if err != nil {
		writeFailure(w, err)
		return
	}
	setSessionCookie(w, r, secret)
	writeJSON(w, http.StatusOK, u)
}

// loginTwoFactor finishes a sign-in that answered 202 two_factor_required
// with a code from the authenticator app or a backup code.
func (s *Server) loginTwoFactor(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &body, `{"code": "123456"}`) {
		return
	}
	pending := ""
	if c, err := r.Cookie(pendingCookieName(r)); err == nil {
		pending = c.Value
	}
	u, secret, err := s.Panel.LoginTwoFactor(r.Context(), pending, body.Code, credentials(r, "", ""))
	if err != nil {
		if panel.CodeOf(err) == panel.CodeSignInExpired {
			clearPendingCookie(w, r)
		}
		writeFailure(w, err)
		return
	}
	clearPendingCookie(w, r)
	setSessionCookie(w, r, secret)
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) twoFactorStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.Panel.TwoFactorStatus(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) startTwoFactor(w http.ResponseWriter, r *http.Request) {
	info, err := s.Panel.StartTwoFactor(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// twoFactorCode reads {"code"} for the two-factor routes that need one.
func twoFactorCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Code string `json:"code"`
	}
	ok := decodeJSON(w, r, &body, `{"code": "123456"}`)
	return body.Code, ok
}

func (s *Server) enableTwoFactor(w http.ResponseWriter, r *http.Request) {
	code, ok := twoFactorCode(w, r)
	if !ok {
		return
	}
	codes, err := s.Panel.EnableTwoFactor(r.Context(), actorOf(r), code)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, codes)
}

func (s *Server) disableTwoFactor(w http.ResponseWriter, r *http.Request) {
	code, ok := twoFactorCode(w, r)
	if !ok {
		return
	}
	if err := s.Panel.DisableTwoFactor(r.Context(), actorOf(r), code); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) newBackupCodes(w http.ResponseWriter, r *http.Request) {
	code, ok := twoFactorCode(w, r)
	if !ok {
		return
	}
	codes, err := s.Panel.NewBackupCodes(r.Context(), actorOf(r), code)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, codes)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName(r)); err == nil {
		if err := s.Panel.Logout(r.Context(), c.Value); err != nil {
			writeFailure(w, err)
			return
		}
	}
	clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// logoutEverywhere ends all of the person's sessions, this one included.
func (s *Server) logoutEverywhere(w http.ResponseWriter, r *http.Request) {
	if err := s.Panel.SignOutEverywhere(r.Context(), actorOf(r)); err != nil {
		writeFailure(w, err)
		return
	}
	clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeJSON(w, r, &body, `{"current": "…", "new": "…"}`) {
		return
	}
	if err := s.Panel.ChangePassword(r.Context(), actorOf(r), body.Current, body.New); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setOwnEmail(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email   string `json:"email"`
		Current string `json:"current"`
	}
	if !decodeJSON(w, r, &body, `{"email": "…", "current": "current password"} ("" removes the address)`) {
		return
	}
	u, err := s.Panel.SetOwnEmail(r.Context(), actorOf(r), body.Current, body.Email)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// requestPasswordReset sends a reset link if the address belongs to
// someone. The answer is the same either way.
func (s *Server) requestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if !decodeJSON(w, r, &body, `{"email": "…"}`) {
		return
	}
	if err := s.Panel.RequestPasswordReset(r.Context(), body.Email, clientIP(r)); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body, `{"token": "…", "password": "…"}`) {
		return
	}
	if err := s.Panel.ResetPassword(r.Context(), body.Token, body.Password); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func credentials(r *http.Request, name, password string) panel.Credentials {
	return panel.Credentials{Name: name, Password: password, ClientIP: clientIP(r), UserAgent: r.UserAgent()}
}
