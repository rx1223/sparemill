package cli

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestJobsCSVStreamsThroughCoordinatorSocket(t *testing.T) {
	dir := t.TempDir()
	stop, err := Serve("coordinator", dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/cli/jobs" || r.URL.Query().Get("format") != "csv" {
			t.Errorf("unexpected jobs command: %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"content":"run_id,job_id\r\n1,2\r\n"}`))
	}), func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var out bytes.Buffer
	if err := Run(context.Background(), "coordinator", dir, []string{"jobs", "--csv"}, false, strings.NewReader(""), &out, nil); err != nil || out.String() != "run_id,job_id\r\n1,2\r\n" {
		t.Fatalf("CLI output %q, %v", out.String(), err)
	}
	if _, err := parse("runner", []string{"jobs", "--csv"}, strings.NewReader("")); err == nil {
		t.Fatal("runner role exposed coordinator history")
	}
}
