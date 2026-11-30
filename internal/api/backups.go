package api

import (
	"net/http"
	"strconv"

	"github.com/danielgtmn/ownpanel/internal/panel"
)

// Scheduled backups (#162). Admins only; the panel checks that.
func (s *Server) backupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/backups", s.getBackups)
	mux.HandleFunc("POST /api/backups/test", s.testBackupSettings)
	mux.HandleFunc("POST /api/backups/targets", s.addBackupTarget)
	mux.HandleFunc("GET /api/backups/targets/{id}", s.getBackupTarget)
	mux.HandleFunc("PATCH /api/backups/targets/{id}", s.updateBackupTarget)
	mux.HandleFunc("DELETE /api/backups/targets/{id}", s.removeBackupTarget)
	mux.HandleFunc("POST /api/backups/targets/{id}/test", s.testBackupTarget)
	mux.HandleFunc("PUT /api/backups/targets/{id}/schedule", s.putBackupSchedule)
	mux.HandleFunc("PUT /api/backups/targets/{id}/retention", s.putBackupRetention)
	mux.HandleFunc("POST /api/backups/targets/{id}/run", s.runBackupNow)
	mux.HandleFunc("GET /api/backups/targets/{id}/runs", s.getBackupRuns)
	mux.HandleFunc("GET /api/backups/targets/{id}/snapshots", s.getBackupSnapshots)
	mux.HandleFunc("GET /api/backups/recovery-key", s.getRecoveryKey)
	mux.HandleFunc("POST /api/backups/recovery-key/confirm", s.confirmRecoveryKey)
}

// getRecoveryKey answers the recovery key while no admin confirmed it is
// kept safe; 404 after that.
func (s *Server) getRecoveryKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.Panel.RecoveryKey(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"recovery_key": key})
}

func (s *Server) confirmRecoveryKey(w http.ResponseWriter, r *http.Request) {
	if err := s.Panel.ConfirmRecoveryKey(r.Context(), actorOf(r)); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getBackups(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.BackupStatus(r.Context(), actorOf(r))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

const backupSettingsExample = `{"type": "s3", "endpoint": "https://fsn1.your-objectstorage.com", "region": "fsn1", "bucket": "my-backups", "access_key_id": "…", "secret_access_key": "…"}`

// testBackupSettings answers 200 with {"ok": false, "error": …} when the
// connection fails: that is a result, not a bad request.
func (s *Server) testBackupSettings(w http.ResponseWriter, r *http.Request) {
	var body panel.BackupTargetSettings
	if !decodeJSON(w, r, &body, backupSettingsExample) {
		return
	}
	v, err := s.Panel.TestBackupSettings(r.Context(), actorOf(r), body)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// addBackupTarget answers 201 with the target and, while no admin
// confirmed it, the recovery key.
func (s *Server) addBackupTarget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string                     `json:"name"`
		Settings  panel.BackupTargetSettings `json:"settings"`
		Schedule  *panel.BackupSchedule      `json:"schedule"`
		Retention *panel.BackupRetention     `json:"retention"`
		Parts     []string                   `json:"parts"`
	}
	if !decodeJSON(w, r, &body, `{"name": "Storage Box", "settings": `+backupSettingsExample+`}`) {
		return
	}
	v, err := s.Panel.AddBackupTarget(r.Context(), actorOf(r), panel.BackupTargetInput{
		Name: body.Name, Settings: body.Settings, Schedule: body.Schedule, Retention: body.Retention, Parts: body.Parts,
	})
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) getBackupTarget(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.BackupTarget(r.Context(), actorOf(r), r.PathValue("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) updateBackupTarget(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     *string                     `json:"name"`
		Settings *panel.BackupTargetSettings `json:"settings"`
		Parts    *[]string                   `json:"parts"`
	}
	if !decodeJSON(w, r, &body, `{"name": "Storage Box"} or {"settings": {"type": "sftp", "password": "…"}} or {"parts": ["panel", "sites"]}`) {
		return
	}
	v, err := s.Panel.UpdateBackupTarget(r.Context(), actorOf(r), r.PathValue("id"), panel.BackupTargetChange{
		Name: body.Name, Settings: body.Settings, Parts: body.Parts,
	})
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) removeBackupTarget(w http.ResponseWriter, r *http.Request) {
	if err := s.Panel.RemoveBackupTarget(r.Context(), actorOf(r), r.PathValue("id")); err != nil {
		writeFailure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testBackupTarget(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.TestBackupTarget(r.Context(), actorOf(r), r.PathValue("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putBackupSchedule(w http.ResponseWriter, r *http.Request) {
	var body panel.BackupSchedule
	if !decodeJSON(w, r, &body, `{"times": ["03:00"], "alert_after_days": 3}`) {
		return
	}
	v, err := s.Panel.SetBackupSchedule(r.Context(), actorOf(r), r.PathValue("id"), body)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putBackupRetention(w http.ResponseWriter, r *http.Request) {
	var body panel.BackupRetention
	if !decodeJSON(w, r, &body, `{"last": 0, "daily": 7, "weekly": 4, "monthly": 6}`) {
		return
	}
	v, err := s.Panel.SetBackupRetention(r.Context(), actorOf(r), r.PathValue("id"), body)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// runBackupNow answers 202: the backup runs outside the daemon; GET
// /api/backups shows it running and its result.
func (s *Server) runBackupNow(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.RunBackupNow(r.Context(), actorOf(r), r.PathValue("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *Server) getBackupRuns(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if q := r.URL.Query().Get("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil {
			writeError(w, http.StatusBadRequest, "limit must be a number")
			return
		}
		limit = n
	}
	v, err := s.Panel.BackupRuns(r.Context(), actorOf(r), r.PathValue("id"), limit)
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": v})
}

func (s *Server) getBackupSnapshots(w http.ResponseWriter, r *http.Request) {
	v, err := s.Panel.BackupSnapshots(r.Context(), actorOf(r), r.PathValue("id"))
	if err != nil {
		writeFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": v})
}
