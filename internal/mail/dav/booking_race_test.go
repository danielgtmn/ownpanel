package dav

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// With the worker running (woken by every commit, as in production), a
// booking PUT answers only after the room did: a GET right after it shows
// the room's answer, never the pending 1.2.
func TestBookingAnsweredBeforePutReturnsWithWorker(t *testing.T) {
	e := roomEnv(t, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.h.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	for i := 0; i < 20; i++ {
		uid := fmt.Sprintf("race-%d", i)
		day := fmt.Sprintf("202612%02d", 1+i)
		r := e.as("PUT", calPath+uid+".ics", putHdr, roomEvent(uid, alice, day+"T090000Z", day+"T100000Z", ""))
		expect(t, r, http.StatusCreated)
		l := roomLine(e.as("GET", calPath+uid+".ics", nil, "").body)
		if !strings.Contains(l, "PARTSTAT=ACCEPTED") || !strings.Contains(l, "SCHEDULE-STATUS=2.0") {
			t.Fatalf("%s: the PUT answered before the room: %s", uid, l)
		}
	}
}
