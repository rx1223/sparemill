package worker

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// Run as the very same guest user as the temporary GitHub listener, with no
// identity, JIT configuration or host volume. A second, fresh builder must be
// able to consume the layers exported by the first. No registry upload or
// GitHub cache credentials are involved.
const smokeBuild = `set -euo pipefail
` + dockerEnvironment + `test "$(id -u)" -ne 0
test -S "$XDG_RUNTIME_DIR/docker.sock"
test ! -S /run/docker.sock
cd "$HOME"
mkdir image
printf 'sample\n' >image/payload
printf 'FROM scratch\nCOPY payload /payload\n' >image/Dockerfile
docker buildx create --driver docker-container --name first
docker buildx build --builder first --load -t sparemill-smoke:first --cache-to type=local,dest=layers,mode=max image
docker buildx rm first
test -s layers/index.json
docker buildx create --driver docker-container --name second
docker buildx build --builder second --load -t sparemill-smoke:second --cache-from type=local,src=layers --progress=plain image >result 2>&1
grep -q ' CACHED' result
docker image inspect sparemill-smoke:second >/dev/null
`

func TestDockerSmokeScriptSyntax(t *testing.T) {
	check := exec.Command("bash", "-n")
	check.Stdin = strings.NewReader(smokeBuild)
	if err := check.Run(); err != nil {
		t.Fatal(err)
	}
}

// SPAREMILL_DOCKER_SMOKE=1 go test -count=1 -timeout=25m -run '^TestMultipassRootlessDockerSmoke$' -v ./internal/worker
func TestMultipassRootlessDockerSmoke(t *testing.T) {
	if os.Getenv("SPAREMILL_DOCKER_SMOKE") != "1" {
		t.Skip("requires explicit opt-in, Multipass and network access")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	lock, err := hostLock()
	if err != nil {
		t.Fatal("host is busy; pause Runner before testing")
	}
	defer lock.Close()
	bin, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	m := multipass{bin: bin}
	if err := m.checkIdle(ctx); err != nil {
		t.Fatal("host has another SpareMill VM or cannot list instances")
	}
	if b := hostAdmission(ctx, Resources{}); b.State != "" {
		t.Fatal("host admission blocked:", b.State)
	}
	lease := protocol.Lease{ID: "docker-smoke", CPUs: 2, MemoryMiB: 4096, Docker: true}
	logical, total, available, err := Capacity()
	cpu, mem := Shareable(logical, total, available, Resources{})
	if err != nil || cpu < lease.CPUs || mem < lease.MemoryMiB {
		t.Fatal("insufficient free resources for a 2 CPU, 4 GiB VM")
	}
	// Retain the recovery journal if cleanup fails, including interrupted launches.
	m.dir, err = os.MkdirTemp("", "sparemill-docker-smoke-")
	if err != nil {
		t.Fatal("cannot create a temporary journal directory")
	}
	i, err := m.prepare(ctx, lease.ID)
	if err != nil {
		_ = os.Remove(m.dir)
		t.Fatal("cannot prepare guest")
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		if _, err := m.cleanup(clean); err != nil {
			t.Errorf("could not confirm cleanup of %s, temporary journal retained in %s", i.Name, filepath.Base(m.dir))
			return
		}
		if err := sendReceipt(clean, nil, m.dir); err != nil || os.Remove(m.dir) != nil {
			t.Error("guest purged, smoke journal removal failed")
			return
		}
		t.Log("Multipass confirmed deletion of the disposable VM")
	}()
	t.Log("Creating isolated Ubuntu 24.04 guest")
	if err := m.launch(ctx, i, &lease); err != nil {
		t.Fatal("VM launch failed")
	}
	if err := m.verify(ctx, i); err != nil {
		t.Fatal("VM ownership check failed")
	}
	run := func(stage, script string, ci bool) {
		t.Helper()
		t.Log(stage)
		args := []string{"sudo", "-n"}
		if ci {
			args = append(args, "-H", "-u", "ci")
		}
		args = append(args, "bash", "-s")
		var out bytes.Buffer
		// Never display guest output. A failing shell line number is sufficient.
		prefix := "trap 'echo SMOKE_LINE=$((LINENO-1))' ERR\n"
		if err := m.guest(ctx, i.Name, prefix+script, &out, args...); err != nil {
			match := regexp.MustCompile(`SMOKE_LINE=[0-9]+`).Find(out.Bytes())
			t.Fatalf("%s failed (%s)", stage, match)
		}
	}
	run("Preparing unprivileged ci user and egress rules", prepareGuest, false)
	run("Installing rootless Docker and Buildx", dockerBootstrap, false)
	run("Exporting layers and importing in a fresh builder", smokeBuild, true)
}
