package imapd

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/mail/directory"
	"github.com/danielgtmn/ownpanel/internal/mail/signin"
	"github.com/danielgtmn/ownpanel/internal/mail/storage"
)

// TestShutdownRightAfterServe: a listener that is closed while Serve is
// still starting (the mail service stops right after a reload opened it)
// stops cleanly: no data race (go test -race, #202), Serve neither hangs
// nor fails, and the port is released.
func TestShutdownRightAfterServe(t *testing.T) {
	st, err := storage.Open(t.TempDir(), storage.Options{Quota: func(string) int64 { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := testConfig(t)
	dir := directory.New(cfg)
	kp, err := tls.X509KeyPair([]byte(cfg.Certificates[0].CertPEM), []byte(cfg.Certificates[0].KeyPEM))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		srv := New(Options{
			Store:     st,
			Directory: func() *directory.Directory { return dir },
			SignIn:    signin.New(signin.Options{Slots: slots}),
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{kp}},
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ln) }()
		// Vary where the Serve goroutine is when Shutdown comes: not yet
		// started, registering its listener, or already accepting.
		for range i % 4 {
			runtime.Gosched()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := srv.Shutdown(ctx); err != nil {
			t.Fatalf("round %d: shutdown: %v", i, err)
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("round %d: serve: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d: Serve still running after Shutdown", i)
		}
		// The port is released, also when Shutdown came before Serve.
		if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("round %d: listener still open: %v", i, err)
		}
	}
}
