package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestWaitSmokeDispatchOnceAndFollowThroughDeletion(t *testing.T) {
	const id = "check/a+b"
	dispatches, reads := 0, 0
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/cli/smoke" || r.Host != "local-ci" {
			t.Fatalf("unexpected path or host %s", r.URL)
		}
		if r.Method == "POST" {
			dispatches++
			raw, _ := io.ReadAll(r.Body)
			if r.Header.Get("Content-Type") != "application/json" || string(raw) != `{"arch":"arm64"}` {
				t.Fatal("incorrect dispatch")
			}
			return jsonResponse(200, `{"check_id":"check/a+b","status":"running"}`)
		}
		if r.Method != "GET" || r.URL.Query().Get("check_id") != id || r.Body != nil {
			t.Fatal("polling must use a GET bound to the original check")
		}
		reads++
		switch reads {
		case 1:
			return jsonResponse(502, `{"error":"temporary GitHub failure"}`)
		case 2:
			return jsonResponse(200, `{"check_id":"check/a+b","status":"pending_cleanup"}`)
		case 3:
			return nil, errors.New("connection reset")
		default:
			return jsonResponse(200, `{"check_id":"check/a+b","status":"passed","job_url":"job","run_url":"run","job_id":9007199254740993}`)
		}
	})}
	first, err := call(context.Background(), client, "smoke", object{"arch": "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := waitSmoke(ctx, client, first, time.Millisecond)
	if err != nil || dispatches != 1 || reads != 4 || res["check_id"] != id || res["status"] != "passed" || fmt.Sprint(res["job_id"]) != "9007199254740993" {
		t.Fatal(res, err, dispatches, reads)
	}
}

func TestWaitSmokeRetainsObservedCheckOnTimeoutOrReplacement(t *testing.T) {
	const current = `{"status":"pending_cleanup","check_id":"one","job_url":"last-job","run_url":"last-run"}`
	for _, mode := range []string{"timeout", "conflict", "different ID"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return jsonResponse(200, current)
				}
				switch mode {
				case "conflict":
					return jsonResponse(409, `{"error":"check ID replaced"}`)
				case "different ID":
					return jsonResponse(200, `{"check_id":"two","status":"passed","run_url":"unrelated"}`)
				default:
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
			})}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			res, err := waitSmoke(ctx, client, object{"status": "running", "check_id": "one"}, time.Millisecond)
			if err == nil || res["check_id"] != "one" || res["status"] != "pending_cleanup" || res["job_url"] != "last-job" || res["run_url"] != "last-run" {
				t.Fatal(res, err)
			}
			if (mode == "timeout") != errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(mode, err)
			}
			if calls != 2 {
				t.Fatal("unexpected number of polls", calls)
			}
		})
	}
}

func TestWaitSmokeOnlyPassedSucceeds(t *testing.T) {
	client := &http.Client{Transport: testTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("terminal or unknown status must not poll")
		return nil, nil
	})}
	for _, status := range []string{"passed", "failed", "incomplete", "unexpected", "no_test"} {
		first := object{"check_id": "one", "status": status}
		if status == "no_test" {
			first["check_id"] = ""
		}
		res, err := waitSmoke(context.Background(), client, first, time.Millisecond)
		if (err == nil) != (status == "passed") || res["status"] != status {
			t.Fatal(status, res, err)
		}
	}
}

func TestCallDoesNotLeakSecretsFromErrors(t *testing.T) {
	for _, key := range []string{"token", "code", "pem"} {
		for _, body := range []string{`{"error":"unable to use super-secret-value"}`, "<html>super-secret-value</html>"} {
			calls := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || strings.Contains(r.URL.String(), "super-secret-value") {
					t.Fatal("secret did not stay in POST body")
				}
				return jsonResponse(400, body)
			})}
			data, err := call(context.Background(), client, "configure", object{key: "super-secret-value"})
			if data != nil || err == nil || strings.Contains(err.Error(), "super-secret-value") || calls != 1 {
				t.Fatal("command error must not expose credentials or repeat submission")
			}
		}
	}
}
