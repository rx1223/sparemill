package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"go.yaml.in/yaml/v3"
)

type routeFixture struct {
	value  string
	denied bool
	reads  int
	writes []string
}

func routeAPI(t *testing.T, f *fixture, c *Coordinator) *routeFixture {
	api := &routeFixture{}
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo")
		if !strings.HasPrefix(path, "/actions/variables") {
			return f.reply(r)
		}
		if r.Header.Get("Authorization") != "Bearer controller-secret" {
			t.Fatal("wrong API identity")
		}
		if api.denied {
			return queueReply(403, nil), nil
		}
		if r.Method == "GET" && path == hostedPath {
			api.reads++
			if api.value == "" {
				return queueReply(404, nil), nil
			}
			return queueReply(200, hostedValue{hostedVariable, api.value}), nil
		}
		code := 204
		if api.value == "" && r.Method == "POST" && path == "/actions/variables" {
			code = 201
		} else if api.value == "" || r.Method != "PATCH" || path != hostedPath {
			t.Fatalf("unexpected variable request %s %s", r.Method, path)
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != hostedVariable || len(body) != 2 {
			t.Fatal("wrong variable body")
		}
		api.value = body["value"]
		api.writes = append(api.writes, api.value)
		return queueReply(code, nil), nil
	})
	return api
}

func TestHostedOptInAndTraffic(t *testing.T) {
	f, c := newFixture(t)
	api := routeAPI(t, f, c)
	c.MaintainHosted(context.Background(), func(time.Time) []deviceapi.DeviceSnapshot { t.Fatal("monitor is disabled"); return nil })
	if api.reads != 0 || len(api.writes) != 0 {
		t.Fatal("disabled routes must not touch variables")
	}
	c.settings.HostedFallback = true
	c.settings.DefaultArch = "arm64"
	if err := c.ResetHosted(context.Background()); err != nil {
		t.Fatal(err)
	}
	ready := deviceapi.DeviceSnapshot{State: "available", CapacityKnown: true, Arch: "arm64", CPUs: 2, MemoryMiB: 3072, Docker: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A buffered tick for each new observation keeps the clock deterministic.
	ticks := make(chan time.Time, 8)
	for range cap(ticks) {
		ticks <- f.now
	}
	states := []string{"local", "local", "arm64", "local", "local", "local", "arm64", "arm64", "local"}
	i := 0
	c.monitorRoutes(ctx, func(time.Time) []deviceapi.DeviceSnapshot {
		if i >= len(states) || api.value != states[i] {
			t.Fatalf("observation %d, variable = %q", i, api.value)
		}
		f.now = f.now.Add(15 * time.Second)
		i++
		switch i {
		case 3, 4, 8:
			return []deviceapi.DeviceSnapshot{ready}
		case len(states):
			cancel()
		}
		return nil
	}, ticks)
	if i != len(states) || !slices.Equal(api.writes, []string{"local", "arm64", "local", "arm64", "local"}) {
		t.Fatalf("observations %d updates %v", i, api.writes)
	}
	if s := c.HostedStatus(); !s.Enabled || s.Target != "local" || s.Error != "" || s.RunsOn != HostedRunsOn || s.CheckedAt.IsZero() {
		t.Fatalf("last sync: %+v", s)
	}
}

func TestHostedGuardrails(t *testing.T) {
	f, c := newFixture(t)
	api := routeAPI(t, f, c)
	ctx := context.Background()
	if c.hostedTarget(nil) != "local" {
		t.Fatal("unknown architecture selected a paid runner")
	}
	c.settings.DefaultArch = "x64"
	c.settings.Docker = true
	d := deviceapi.DeviceSnapshot{State: "available", CapacityKnown: true, Arch: "x64", CPUs: 2, MemoryMiB: 3072, Docker: true}
	for _, change := range []func(*deviceapi.DeviceSnapshot){
		func(d *deviceapi.DeviceSnapshot) { d.State = "unknown" },
		func(d *deviceapi.DeviceSnapshot) { d.State = "paused" },
		func(d *deviceapi.DeviceSnapshot) { d.CapacityKnown = false },
		func(d *deviceapi.DeviceSnapshot) { d.CPUs-- },
		func(d *deviceapi.DeviceSnapshot) { d.MemoryMiB-- },
		func(d *deviceapi.DeviceSnapshot) { d.Arch = "arm64" },
		func(d *deviceapi.DeviceSnapshot) { d.Docker = false },
	} {
		bad := d
		change(&bad)
		if c.hostedTarget([]deviceapi.DeviceSnapshot{bad}) != "x64" || c.hostedTarget([]deviceapi.DeviceSnapshot{bad, d}) != "local" {
			t.Fatalf("capacity check failed for %+v", bad)
		}
	}
	c.settings.CPUs = 4
	if c.hostedTarget(nil) != "local" {
		t.Fatal("oversize settings must stay local")
	}
	c.settings.CPUs = 2
	api.value = "someone-elses-variable"
	if !errors.Is(c.ResetHosted(ctx), errHostedConflict) || len(api.writes) != 0 {
		t.Fatal("overwrote unknown variable")
	}
	api.value = "local"
	f.private = false
	reads := api.reads
	if c.ResetHosted(ctx) == nil || api.reads != reads {
		t.Fatal("accessed public repository variable")
	}
	f.private = true
	api.denied = true
	if !errors.Is(c.ResetHosted(ctx), errHostedScope) || c.HostedStatus().Error == "" {
		t.Fatal("permission failure hidden")
	}
	api.denied = false
	if err := c.ResetHosted(ctx); err != nil || c.HostedStatus().Error != "" || len(api.writes) != 1 {
		t.Fatal("did not verify restored write access")
	}
}

func TestWorkflowPreviewRouting(t *testing.T) {
	j := WorkflowJobPreview{Prefix: "runs-on: "}
	check := func(label, want string) {
		t.Helper()
		if got := j.Routing(label); got != want {
			t.Fatalf("routing %s = %q, want %q for %+v", label, got, want, j)
		}
	}
	check("", "manual")
	check("sparemill", "local")
	j.HostedFallback = "ubuntu-latest"
	check("sparemill", "conditional")
	j.useHosted = true
	check("sparemill", "variable")
	check("sparemill-arm64", "conditional")
	j.PinnedArch = "arm64"
	check("sparemill", "conditional")
	j.Problem = "unsupported"
	check("sparemill", "manual")
}

func TestWorkflowHostedAndDockerPreview(t *testing.T) {
	for _, original := range []string{"ubuntu-latest", "sparemill"} {
		for _, direct := range []bool{true, false} {
			on := "on: [push, pull_request]"
			if direct {
				on = "on:\n  push:\n    branches: [main]"
			}
			source := on + "\njobs:\n  test:\n    runs-on: '" + original + "' # preserve\n    steps:\n      - run: docker build .\n"
			jobs, _, err := previewWithOptions([]byte(source), "main", Settings{HostedFallback: true, Docker: true})
			if err != nil || len(jobs) != 1 {
				t.Fatal(err)
			}
			j := jobs[0]
			line := j.Replacement("sparemill")
			var parsed map[string]string
			if yaml.Unmarshal([]byte(line), &parsed) != nil || !strings.HasSuffix(line, " # preserve") {
				t.Fatalf("bad replacement %q %s", line, j.Problem)
			}
			value := parsed["runs-on"]
			if direct && value != strings.TrimPrefix(HostedRunsOn, "runs-on: ") || !direct && (!strings.Contains(value, defaultRoute) || !strings.Contains(value, "("+hostedChoice+") || '"+original+"'")) {
				t.Fatal(value)
			}
			if strings.Contains(j.Replacement("sparemill-x64"), hostedVariable) {
				t.Fatal("overrode explicit architecture")
			}
		}
	}
}

func TestAutoArchitectureHostedTarget(t *testing.T) {
	_, c := newFixture(t)
	c.settings.DefaultArch = AutoArch
	c.settings.HostedFallback = true
	c.settings.Docker = true
	arm := deviceapi.DeviceSnapshot{State: "available", CapacityKnown: true, Arch: "arm64", CPUs: 2, MemoryMiB: 3072, Docker: true}
	x64 := arm
	x64.Arch = "x64"
	for _, devices := range [][]deviceapi.DeviceSnapshot{{arm}, {x64}, {arm, x64}} {
		if c.hostedTarget(devices) != "local" {
			t.Fatalf("fell back despite a compatible device: %+v", devices)
		}
	}
	arm.State, x64.Docker = "paused", false
	if c.hostedTarget([]deviceapi.DeviceSnapshot{arm, x64}) != "x64" {
		t.Fatal("expected standard hosted x64 with neither device eligible")
	}
	for _, arch := range []string{"", "auto", "riscv64"} {
		if MatchesArch(AutoArch, arch) {
			t.Fatalf("accepted invalid device architecture %q", arch)
		}
	}
}
