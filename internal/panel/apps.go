package panel

import (
	"context"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Apps. Sites will be able to run a program of their own (#32), run by a
// separate service as a user of its own (internal/apps/worker); the panel
// only talks to its socket. Here, for now: whether this server can run
// apps, and why not. Sites that run as an app come with #143.

// AppService is the app service as the panel uses it. *apps.Client
// satisfies it; see there for what each method does.
type AppService interface {
	Status(ctx context.Context) (apps.Status, error)
}

// AppAvailability says whether this server can run apps.
type AppAvailability struct {
	Available bool `json:"available"`
	// Reason is one of the apps.Unavailable* codes; Detail the technical
	// cause for administrators.
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Apps is how many apps there are, MaxApps how many there may be;
	// Running how many versions run, Failing how many keep crashing or
	// cannot start, Unhealthy how many run but fail their health check.
	Apps      int `json:"apps"`
	MaxApps   int `json:"max_apps"`
	Running   int `json:"running"`
	Failing   int `json:"failing"`
	Unhealthy int `json:"unhealthy"`
	// MaxMemoryBytes and MaxCPUMillis are the most one app may use,
	// DefaultMemoryBytes and DefaultCPUMillis what it gets without asking;
	// AppBytes is its disk space.
	MaxMemoryBytes     int64 `json:"max_memory_bytes"`
	MaxCPUMillis       int   `json:"max_cpu_millis"`
	DefaultMemoryBytes int64 `json:"default_memory_bytes"`
	DefaultCPUMillis   int   `json:"default_cpu_millis"`
	AppBytes           int64 `json:"app_bytes"`
	// DiskBytes and FreeBytes describe the disk apps have together.
	DiskBytes int64 `json:"disk_bytes"`
	FreeBytes int64 `json:"free_bytes"`
}

var appReasons = map[string]bool{
	apps.UnavailableOff: true, apps.UnavailableSystem: true, apps.UnavailableRuntime: true,
	apps.UnavailableInstall: true, apps.UnavailableLimits: true, apps.UnavailableDisk: true,
	apps.UnavailableNetwork: true, apps.UnavailablePreparing: true, apps.UnavailableWorker: true,
	apps.UnavailableNotConfigured: true,
}

func knownAppReason(r string) bool { return appReasons[r] }

// AppAvailability tells administrators whether this server can run apps,
// and if not, why.
func (s *Service) AppAvailability(ctx context.Context, a Actor) (AppAvailability, error) {
	if err := needAdmin(a); err != nil {
		return AppAvailability{}, err
	}
	var out AppAvailability
	if s.apps == nil {
		out.Reason = apps.UnavailableNotConfigured
		out.Detail = "the panel was started without -app-service"
		if reason, detail, ok := readServiceState(s.appsStateFile, knownAppReason); ok {
			out.Reason, out.Detail = reason, detail
		}
		return out, nil
	}
	qctx, cancel := context.WithTimeout(ctx, buildStatusTimeout)
	defer cancel()
	st, err := s.apps.Status(qctx)
	if err != nil {
		// The service is not running: install.sh may know why.
		out.Reason = apps.UnavailableWorker
		out.Detail = "the app service does not answer (systemctl status ownpanel-apps)"
		if reason, detail, ok := readServiceState(s.appsStateFile, knownAppReason); ok {
			out.Reason, out.Detail = reason, detail
		}
		return out, nil
	}
	out.Available = st.Available
	out.Reason, out.Detail = st.Reason, st.Detail
	if out.Available {
		out.Reason, out.Detail = "", ""
	} else if !knownAppReason(out.Reason) {
		out.Reason = apps.UnavailableWorker
	}
	out.Apps, out.MaxApps, out.Running, out.Failing, out.Unhealthy = st.Apps, st.MaxApps, st.Running, st.Failing, st.Unhealthy
	out.MaxMemoryBytes, out.MaxCPUMillis = st.MaxLimits.MemoryBytes, st.MaxLimits.CPUMillis
	out.DefaultMemoryBytes, out.DefaultCPUMillis = st.DefaultLimits.MemoryBytes, st.DefaultLimits.CPUMillis
	out.AppBytes, out.DiskBytes, out.FreeBytes = st.AppBytes, st.DiskBytes, st.FreeBytes
	out.Detail = cleanDetail(out.Detail)
	return out, nil
}
