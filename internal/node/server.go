package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sahand363/sark/internal/devices"
)

// Server side: the online panel reaches a paired node through the hub.

// ParseRef reads "device:<id>" (a pc_node provider's base URL).
func ParseRef(ref string) (int64, error) {
	s, ok := strings.CutPrefix(strings.TrimSpace(ref), "device:")
	id, err := strconv.ParseInt(s, 10, 64)
	if !ok || err != nil || id <= 0 {
		return 0, errors.New("PC node provider: base URL must be device:<id>; pick the PC again in Settings > Providers")
	}
	return id, nil
}

// Ref is the provider base URL for a node device.
func Ref(id int64) string { return "device:" + strconv.FormatInt(id, 10) }

// Transport is an http.RoundTripper that sends OpenAI-style requests to the
// model server on a node PC ("http.request"). Responses stream: the body is
// fed chunk by chunk as the node reads it, and closing the body or ending
// the request context cancels the call on the PC.
type Transport struct {
	Hub    *devices.Hub
	Device int64
	// HeadTimeout bounds the wait for the PC to answer at all (status line).
	// LM Studio may need minutes to load a model and read a long prompt, so
	// the default is generous; the request context still applies.
	HeadTimeout time.Duration
}

// OfflineError explains a node that is not connected.
func OfflineError(name string) error {
	if name == "" {
		name = "the PC"
	}
	return fmt.Errorf("%s is offline: start sark on that PC and check Settings > Online server there (it connects by itself)", name)
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	if i := strings.Index(path, "/v1/"); i >= 0 {
		path = path[i+3:]
	}
	p := HTTPParams{Method: req.Method, Path: path, Headers: map[string]string{}}
	for _, k := range []string{"Content-Type", "Accept"} {
		if v := req.Header.Get(k); v != "" {
			p.Headers[k] = v
		}
	}
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		p.Body = string(b)
	}
	if !t.Hub.Online(t.Device) {
		return nil, OfflineError("")
	}
	ctx := req.Context()
	pr, pw := io.Pipe()
	head := make(chan HTTPHead, 1)
	fail := make(chan error, 1)
	go func() {
		got := false
		_, err := t.Hub.CallStream(ctx, t.Device, "http.request", p, func(raw json.RawMessage) error {
			if !got {
				var h HTTPHead
				if err := json.Unmarshal(raw, &h); err != nil || h.Status == 0 {
					return errors.New("bad answer from the PC")
				}
				got = true
				head <- h
				return nil
			}
			var b HTTPBody
			if err := json.Unmarshal(raw, &b); err != nil {
				return err
			}
			_, err := pw.Write(b.B)
			return err
		})
		if err != nil && devices.IsCode(err, devices.ErrCodeOffline) {
			err = OfflineError("")
		}
		if !got {
			if err == nil {
				err = errors.New("the PC ended the call without an answer")
			}
			fail <- err
			pw.CloseWithError(err)
			return
		}
		if err == nil {
			err = io.EOF
		}
		pw.CloseWithError(err)
	}()
	wait := t.HeadTimeout
	if wait <= 0 {
		wait = 10 * time.Minute
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case h := <-head:
		resp := &http.Response{StatusCode: h.Status, Status: fmt.Sprintf("%d %s", h.Status, http.StatusText(h.Status)),
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: pr, Request: req, ContentLength: -1}
		for k, v := range h.Headers {
			resp.Header.Set(k, v)
		}
		return resp, nil
	case err := <-fail:
		pr.Close()
		return nil, err
	case <-timer.C:
		pr.CloseWithError(errors.New("timeout"))
		return nil, errors.New("the PC's model server did not answer in " + wait.String())
	}
}

// Call runs one folder/command method on a node and decodes its answer,
// turning device errors into plain sentences for the model.
func Call(ctx context.Context, hub *devices.Hub, id int64, name, method string, params, out any) error {
	if !hub.Online(id) {
		return OfflineError(name)
	}
	err := hub.Call(ctx, id, method, params, out)
	if err == nil {
		return nil
	}
	var de *devices.Error
	if errors.As(err, &de) {
		switch de.Code {
		case devices.ErrCodeOffline:
			return OfflineError(name)
		case devices.ErrCodeDenied:
			return fmt.Errorf("refused by the PC: %s (only the folders shared in the desktop app are reachable)", de.Message)
		}
	}
	return err
}
