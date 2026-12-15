package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerGuestIsOptInAndRootless(t *testing.T) {
	for _, docker := range []bool{false, true} {
		t.Run(map[bool]string{false: "standard", true: "docker"}[docker], func(t *testing.T) {
			m, dir := fakeMultipass(t)
			lease := testLease()
			lease.Docker = docker
			ctx := context.Background()
			if err := runLease(ctx, fakeClient{}, m, "arm64", lease, func(Status) {}, allowLaunch); err != nil {
				t.Fatal(err)
			}
			args, err := os.ReadFile(filepath.Join(dir, "argv"))
			if err != nil {
				t.Fatal(err)
			}
			got := string(args)
			setup := strings.Index(got, "bash -s -- docker")
			submit := strings.Index(got, "local-ci-control submit")
			if (setup >= 0) != docker || submit < 0 || setup > submit || strings.Contains(got, lease.JITConfig) {
				t.Fatal("unexpected Docker opt-in, ordering or credential")
			}
			if _, err := m.cleanup(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, want := range []string{"systemctl mask docker.service docker.socket", "test ! -S /run/docker.sock", "docker-ce-rootless-extras", "docker-buildx-plugin", "as_ci dockerd-rootless-setuptool.sh install", "name=rootless", "as_ci docker buildx version", "ip6tables -I OUTPUT", "iptables -I OUTPUT"} {
		if !strings.Contains(dockerBootstrap, want) {
			t.Fatalf("missing rootless guest prerequisite %q", want)
		}
	}
	for _, unwanted := range []string{"chmod 666", "usermod", "docker.sock:/", "--privileged", "sysctl -w"} {
		if strings.Contains(dockerBootstrap, unwanted) {
			t.Fatalf("unexpected privilege grant: %s", unwanted)
		}
	}
	if !strings.Contains(startRunner, "DOCKER_HOST=\"unix://$XDG_RUNTIME_DIR/docker.sock\"") {
		t.Fatal("missing per-user socket")
	}
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(dockerBootstrap)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Docker setup script: %v %s", err, output)
	}
}

func TestDockerSetupFailureNeverStartsListener(t *testing.T) {
	m, dir := fakeMultipass(t)
	body, err := os.ReadFile(m.bin)
	if err != nil {
		t.Fatal(err)
	}
	block := strings.Replace(string(body), `*"bash -s --"*)`, `*"bash -s -- docker"*) cat >/dev/null; exit 1 ;;
  *"bash -s --"*)`, 1)
	if err := os.WriteFile(m.bin, []byte(block), 0700); err != nil {
		t.Fatal(err)
	}
	lease := testLease()
	lease.Docker = true
	ctx := context.Background()
	err = runLease(ctx, fakeClient{}, m, "x64", lease, func(Status) {}, allowLaunch)
	if err == nil || !strings.Contains(err.Error(), "Docker") || strings.Contains(err.Error(), lease.JITConfig) {
		t.Fatal("Docker initialization failure must stop before JIT")
	}
	if _, err := os.Stat(filepath.Join(dir, "jit-stdin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("one-use credential reached a partially initialized Docker VM")
	}
	if _, err := m.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
}
