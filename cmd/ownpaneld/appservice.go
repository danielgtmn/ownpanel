package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/worker"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// runAppService runs the app service (ownpanel-apps.service, as the user
// ownpanel-apps) until SIGTERM or SIGINT. It never logs environment
// variables or what apps print. Stopping it stops no app.
//
// With -runtime it runs the runtime agent instead
// (ownpanel-apps-runtime.service): the long-lived process every container
// runs below, which runs Podman for the app service (see
// internal/apps/worker/agent.go).
//
// With -load-image FILE it only loads an image archive into the store and
// exits: for tests, and for administrators until images are built on the
// server (#142). Run it as the app user.
func runAppService(args []string) error {
	fs := flag.NewFlagSet("app-service", flag.ExitOnError)
	socket := fs.String("socket", apps.DefaultSocket, "Unix socket the panel talks to the app service through")
	agent := fs.String("agent", "/run/ownpanel-apps-runtime/agent.sock", "Unix socket of the runtime agent (with -runtime: the one it listens on)")
	work := fs.String("work", "/var/lib/ownpanel-apps/work", "mount point of the app disk (set up by ownpanel-apps-setup)")
	resolvers := fs.String("resolvers", "/run/ownpanel-apps-setup/resolvers", "file with the name servers for apps (written by ownpanel-apps-setup)")
	runDir := fs.String("run-dir", "/run/ownpanel-apps-runtime/podman", "with -runtime: private runtime directory of the container runtime")
	maxApps := fs.Int("max-apps", 20, "how many apps may exist (the quotas ownpanel-apps-setup sets)")
	appSize := fs.String("app-size", "256M", "disk space of one app (the quota ownpanel-apps-setup sets)")
	imagesSize := fs.String("images-size", "4G", "disk space of the images (the quota ownpanel-apps-setup sets)")
	appImagesSize := fs.String("app-images-size", os.Getenv("OWNPANEL_APP_IMAGES_SIZE"), "how much of it the images of one app's versions may take (default: a quarter)")
	dataMount := fs.String("data-mount", "", "the app disk mounted once more without programs (by ownpanel-apps-setup); the apps' data is mounted from there")
	dataSize := fs.String("data-size", "", "room for the data of all apps together (OWNPANEL_APPS_DATA_SIZE; the quotas ownpanel-apps-setup sets)")
	ports := fs.String("ports", "20000-20999", "ports on the server's loopback apps are published on (the range of ownpanel-apps-setup's packet filter)")
	publicPorts := fs.String("public-ports", "", "public ports databases may be exposed on (OWNPANEL_APPS_PUBLIC_PORTS, e.g. "+apps.DefaultPublicPorts+"); empty: none")
	runtimeMode := fs.Bool("runtime", false, "run the runtime agent")
	seccomp := fs.String("seccomp", "/run/ownpanel-apps-setup/seccomp.json", "with -runtime: the system call filter of containers (written by ownpanel-apps-setup, root's)")
	load := fs.String("load-image", "", "load this image archive into the app service's store and exit")
	fs.Parse(args)

	if os.Geteuid() == 0 {
		return errors.New("the app service must not run as root (see ownpanel-apps.service)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *runtimeMode {
		return runAppRuntime(ctx, *agent, *work, *runDir, *seccomp)
	}

	rt := &worker.Podman{Agent: *agent, Work: *work, DataMount: *dataMount, Log: slog.Default()}
	if *load != "" {
		abs, err := filepath.Abs(*load)
		if err != nil {
			return err
		}
		out, err := rt.LoadImage(ctx, abs)
		if out != "" {
			fmt.Println(out)
		}
		return err
	}

	as, err := parseSize(*appSize)
	if err != nil {
		return fmt.Errorf("-app-size: %w", err)
	}
	is, err := parseSize(*imagesSize)
	if err != nil {
		return fmt.Errorf("-images-size: %w", err)
	}
	var ais int64
	if *appImagesSize != "" {
		if ais, err = parseSize(*appImagesSize); err != nil {
			return fmt.Errorf("-app-images-size: %w", err)
		}
	}
	if *dataSize == "" {
		return errors.New("-data-size is missing: OWNPANEL_APPS_DATA_SIZE is not in /etc/ownpanel/apps.env (run install.sh again)")
	}
	ds, err := parseSize(*dataSize)
	if err != nil {
		return fmt.Errorf("-data-size: %w", err)
	}
	first, last, err := parsePorts(*ports)
	if err != nil {
		return fmt.Errorf("-ports: %w", err)
	}
	var firstPublic, lastPublic int
	if strings.TrimSpace(*publicPorts) != "" {
		if firstPublic, lastPublic, err = parsePorts(*publicPorts); err != nil {
			return fmt.Errorf("-public-ports: %w", err)
		}
	}
	w, err := worker.New(worker.Config{
		Work:           *work,
		Resolvers:      *resolvers,
		MaxApps:        *maxApps,
		AppBytes:       as,
		ImagesBytes:    is,
		AppImagesBytes: ais,
		DataBytes:      ds,
		DataMount:      *dataMount,
		FirstPort:      first,
		LastPort:       last,
		FirstPublic:    firstPublic,
		LastPublic:     lastPublic,
		Runtime:        rt,
		Disk:           worker.NewDisk(),
		Guard:          worker.FilterGuard{},
		Logger:         slog.Default(),
	})
	if err != nil {
		return err
	}
	ln, err := worker.Listen(*socket)
	if err != nil {
		return err
	}
	slog.Info("app service starting", "version", version, "socket", *socket, "work", *work, "max_apps", *maxApps)
	err = worker.Serve(ctx, w, ln)
	os.Remove(*socket)
	slog.Info("app service stopped; the apps keep running")
	return err
}

// runAppRuntime runs the runtime agent until ctx ends.
func runAppRuntime(ctx context.Context, socket, work, runDir, seccomp string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(runDir) || !filepath.IsAbs(work) {
		return errors.New("-run-dir and -work must be absolute paths")
	}
	a := &worker.Agent{Log: slog.Default(), Seccomp: seccomp, Work: work, Podman: &sandbox.Podman{
		Home: home, RunDir: runDir,
		Storage: filepath.Join(work, "images", "storage"),
		TmpDir:  filepath.Join(work, "images", "tmp"),
		// For "podman run" only: the unit's private /tmp (PrivateTmp=true,
		// mode 1777), so the apps' user ids reach the mount point Podman
		// makes there. Loading images still unpacks in TmpDir.
		RunTmpDir: "/tmp",
		Service:   "app runtime", LogDriver: "k8s-file",
	}}
	// First, before Podman starts a process of its own (its namespace
	// keeper), which would land in the unit's control group.
	cg, err := sandbox.DelegateCgroups("app runtime", "apps")
	if err != nil {
		a.Problem, a.ProblemReason = err.Error(), apps.UnavailableLimits
		slog.Error("apps cannot run: the control group is not delegated", "err", err)
	}
	a.Cgroups = cg
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		return err
	}
	if err := a.Podman.WriteConfig(); err != nil {
		return err
	}
	// The filter is checked at every request that needs it (it is
	// replaced whenever ownpanel-apps-setup starts), not once here.
	if err := sandbox.CheckRootFile(seccomp); err != nil {
		slog.Warn("the system call filter for apps is not in place yet", "err", err)
	}
	go a.WatchFilter(ctx, 2*time.Second, worker.FilterGuard{}.Protected)
	// systemctl reload (install.sh after it replaced the binary): the
	// runtime finishes the requests it is answering and replaces itself
	// with the new binary (execve: the same process, in the same control
	// group), so its code is current while every app keeps running.
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	for {
		ln, err := worker.ListenAgent(socket)
		if err != nil {
			return err
		}
		slog.Info("app runtime starting", "version", version, "socket", socket, "protocol", worker.AgentProtocol)
		serve, stopServe := context.WithCancel(ctx)
		var reloading atomic.Bool
		go func() {
			select {
			case <-reload:
				reloading.Store(true)
				stopServe()
			case <-serve.Done():
			}
		}()
		// Before a reload the requests may take a while (a container
		// being made); when the unit stops, the apps are what matters.
		err = worker.ServeAgent(serve, a, ln, func() time.Duration {
			if reloading.Load() && ctx.Err() == nil {
				return time.Minute
			}
			return 5 * time.Second
		})
		stopServe()
		if !reloading.Load() || ctx.Err() != nil {
			os.Remove(socket)
			a.StopApps(10 * time.Second)
			return err
		}
		self := os.Args[0]
		if !filepath.IsAbs(self) {
			slog.Error("the app runtime cannot replace itself: it was not started by its full path; restart ownpanel-apps-runtime (every app restarts)", "path", self)
			continue
		}
		slog.Info("app runtime replacing itself with the installed binary; the apps keep running", "binary", self)
		err = syscall.Exec(self, os.Args, os.Environ())
		// Only on failure: the old code keeps serving.
		slog.Error("the app runtime could not replace itself; it keeps running as it was", "err", err)
	}
}

// runSeccompProfile writes the system call filter of builds and apps
// (sandbox.SeccompProfile), made from Podman's default as installed. The
// setup units of builds and apps run it as root, so neither the panel nor
// the services can change the filter.
func runSeccompProfile(args []string) error {
	fs := flag.NewFlagSet("seccomp-profile", flag.ExitOnError)
	out := fs.String("out", "", "file to write")
	fs.Parse(args)
	if *out == "" || !filepath.IsAbs(*out) {
		return errors.New("seccomp-profile needs -out /absolute/path")
	}
	return sandbox.WriteSeccompProfile(*out, sandbox.SeccompDefaults)
}

// parsePorts reads a range like 20000-20999.
func parsePorts(s string) (int, int, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	first, err1 := strconv.Atoi(a)
	last, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || first < 1024 || last > 65535 || last < first {
		return 0, 0, fmt.Errorf("%q is not a range of ports like 20000-20999", s)
	}
	return first, last, nil
}
