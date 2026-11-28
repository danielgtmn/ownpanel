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
	"syscall"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/worker"
)

// runAppService runs the app service (ownpanel-apps.service, as the user
// ownpanel-apps) until SIGTERM or SIGINT. It never logs environment
// variables or what apps print.
//
// With -load-image FILE it only loads an image archive into the service's
// store and exits: for tests, and for administrators until images are
// built on the server (#142). Run it as the app user.
func runAppService(args []string) error {
	fs := flag.NewFlagSet("app-service", flag.ExitOnError)
	socket := fs.String("socket", apps.DefaultSocket, "Unix socket the panel talks to the app service through")
	work := fs.String("work", "/var/lib/ownpanel-apps/work", "mount point of the app disk (set up by ownpanel-apps-setup)")
	resolvers := fs.String("resolvers", "/run/ownpanel-apps-setup/resolvers", "file with the name servers for apps (written by ownpanel-apps-setup)")
	runDir := fs.String("run-dir", "/run/ownpanel-apps/podman", "private runtime directory of the container runtime")
	maxApps := fs.Int("max-apps", 20, "how many apps may exist (the quotas ownpanel-apps-setup sets)")
	appSize := fs.String("app-size", "256M", "disk space of one app (the quota ownpanel-apps-setup sets)")
	imagesSize := fs.String("images-size", "4G", "disk space of the images (the quota ownpanel-apps-setup sets)")
	ports := fs.String("ports", "20000-20999", "ports on the server's loopback apps are published on (the range of ownpanel-apps-setup's packet filter)")
	load := fs.String("load-image", "", "load this image archive into the app service's store and exit")
	fs.Parse(args)

	if os.Geteuid() == 0 {
		return errors.New("the app service must not run as root (see ownpanel-apps.service)")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(*runDir) {
		return errors.New("-run-dir must be an absolute path")
	}
	if err := os.MkdirAll(*runDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(*runDir, 0o700); err != nil {
		return err
	}
	rt := &worker.Podman{Home: home, RunDir: *runDir, Work: *work, Log: slog.Default()}
	if *load != "" {
		abs, err := filepath.Abs(*load)
		if err != nil {
			return err
		}
		out, err := rt.LoadImage(context.Background(), abs)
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
	first, last, err := parsePorts(*ports)
	if err != nil {
		return fmt.Errorf("-ports: %w", err)
	}
	w, err := worker.New(worker.Config{
		Work:        *work,
		Resolvers:   *resolvers,
		MaxApps:     *maxApps,
		AppBytes:    as,
		ImagesBytes: is,
		FirstPort:   first,
		LastPort:    last,
		Runtime:     rt,
		Disk:        worker.NewDisk(),
		Guard:       worker.FilterGuard{},
		Logger:      slog.Default(),
	})
	if err != nil {
		return err
	}
	ln, err := worker.Listen(*socket)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("app service starting", "version", version, "socket", *socket, "work", *work, "max_apps", *maxApps)
	err = worker.Serve(ctx, w, ln)
	os.Remove(*socket)
	slog.Info("app service stopped")
	return err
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
