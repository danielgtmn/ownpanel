package apps

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// PathFollowLog is the last part of the endpoint that streams a version's
// log (after PathApps/{app}/{version}):
//
//	GET /apps/{app}/{version}/log/follow  the end of its log (?bytes=N, as
//	                                      for /log), then every new line as
//	                                      it comes, until the version is
//	                                      removed or the request ends
const PathFollowLog = "/log/follow"

// FollowLog calls line with the last bytes of a version's log (0 for the
// default), line by line, and then with every new line, until ctx ends,
// the version is removed, the service stops or line returns an error.
// Each line is "<time> <text>" (see MaxLogLine), already cleaned and with
// the secrets blanked out by the service; it is cleaned again here, and a
// line longer than the service may send is cut.
func (c *Client) FollowLog(ctx context.Context, app, version string, bytes int, line func(at, text string) error) error {
	p, err := versionPath(app, version, PathFollowLog)
	if err != nil {
		return err
	}
	if bytes > 0 {
		p += "?" + url.Values{"bytes": {strconv.Itoa(bytes)}}.Encode()
	}
	// Not c.hc: its time limit would end the stream.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://app-service"+p, nil)
	if err != nil {
		return err
	}
	resp, err := c.stream().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("app service: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		msg := strings.TrimSpace(strings.Map(printable, strings.ToValidUTF8(string(text), "?")))
		if msg == "" {
			msg = "the app service answered " + resp.Status
		}
		return &Error{Status: resp.StatusCode, Message: msg}
	}
	err = ReadLogLines(resp.Body, line)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// stream is an HTTP client on the same connections without a time limit.
func (c *Client) stream() *http.Client {
	return &http.Client{Transport: c.hc.Transport}
}

// ReadLogLines reads lines of a log as the service sends them and calls
// line for each that has the form of one, cleaned again and cut to
// MaxLogLine. A line longer than a line of the service can be is cut too,
// without reading more of it into memory than that.
func ReadLogLines(r io.Reader, line func(at, text string) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	const most = MaxLogLine + 64
	for {
		raw, err := readLine(br, most)
		if raw != "" {
			if at, text, ok := SplitLogLine(raw); ok {
				if err := line(at, CutLogText(CleanLogText(text))); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// readLine reads up to the next line break and returns at most most bytes
// of the line (without the break); the rest of a longer line is read and
// dropped.
func readLine(br *bufio.Reader, most int) (string, error) {
	var b []byte
	for {
		part, err := br.ReadSlice('\n')
		if len(b) < most {
			b = append(b, part[:min(len(part), most-len(b))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		s := strings.TrimSuffix(string(b), "\n")
		if err == nil || err == io.EOF {
			return s, err
		}
		return s, err
	}
}
