package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Model only the Multipass CLI. Disks are copied from stopped guests, and
// starting the copy must not change the template's ownership marker.
func imageDaemon(t *testing.T) multipass {
	t.Helper()
	root := t.TempDir()
	t.Setenv("SPAREMILL_IMAGE_TEST", root)
	bin := filepath.Join(root, "multipass")
	const fake = `#!/bin/sh
set -eu
cd "$SPAREMILL_IMAGE_TEST"
printf "%s\n" "$1" >> history
boot() {
   printf '%s %s %s\n' "$1" "$(cat "$1/cpus")" "$(cat "$1/memory")" >> boots
   echo Running > "$1/state"
}
case "$1" in
 help) test "$2" = clone && test ! -e no-clone ;;
 list)
   printf '{"list":['
   sep=''
   for vm in localci-* sparemill-base-*;do
      state=$(cat "$vm/state" 2>/dev/null) || continue
      printf '%s{"name":"%s","state":"%s"}' "$sep" "$vm" "$state"
      sep=,
   done
   printf ']}'
   ;;
 launch)
   mkdir "$4"
   sed -n "s/.*content: '\([^']*\)'.*/\1/p" > "$4/marker"
   test "$5" = --cpus && test "$7" = --memory
   echo "$6" > "$4/cpus"
   echo "$8" > "$4/memory"
   boot "$4"
   ;;
 start) boot "$2" ;;
 stop) echo Stopped > "$2/state" ;;
 clone)
   test "$(cat "$2/state")" = Stopped
   test -e "$2/runner" && test -e "$2/tools"
   cp -R "$2" "cloning-$4"
   mv "cloning-$4" "$4"
   ;;
 get|set)
   key=${2%%=*}
   field=${key##*.}
   name=${key#local.}
   name=${name%.*}
   test "$key" = "local.$name.$field"
   case "$field" in cpus|memory) ;; *) exit 93 ;; esac
   if test "$1" = get;then
      cat "$name/$field"
   else
      test "$(cat "$name/state")" = Stopped
      test ! -e fail-set
      value=${2#*=}
      case "$field" in
         cpus) printf '%s\n' "$value" | grep -Eq '^[1-9][0-9]*$' ;;
         memory) printf '%s\n' "$value" | grep -Eq '^[1-9][0-9]*M$' ;;
      esac
      echo "$value" > "$name/$field"
   fi
   ;;
 exec)
   name=$2
   test "$(cat "$name/state")" = Running
   case "$*" in
      *"/etc/local-ci-owner") cat "$name/marker" ;;
      *"control submit")
         test -e "$name/runner" && test ! -e "$name/submitted"
         test ! -e "$name/warm"
         read -r jit
         test -n "$jit"
         touch "$name/submitted"
         ;;
      *"bash -s --"*)
         script=$(mktemp "$name/exec.XXXXXX")
         trap 'rm -f "$script"' EXIT
         cat > "$script"
         /bin/bash -n "$script"
         if grep -q 'installdependencies.sh' "$script";then
            touch "$name/runner"
         elif grep -q 'node.tar.xz' "$script";then
            test ! -e fail-install
            touch "$name/tools"
            if test -e hold-build;then
               touch building
               while test -e hold-build;do sleep .05;done
            fi
         elif grep -q 'cloud-init status' "$script";then
            for arg do marker="$arg";done
            test ! -e fail-before
            echo "$marker" > "$name/marker"
            test ! -e fail-after
            touch "$name/warm"
         elif grep -q '/run/sparemill-warm' "$script";then
            for arg do marker="$arg";done
            test "$marker" = "$(cat "$name/marker")"
            test -e "$name/warm" && test ! -e "$name/submitted"
            mv "$name/warm" "$name/bound"
         else exit 90; fi
         ;;
      *) exit 91 ;;
   esac ;;
 delete)
    test "$2" = --purge
    test ! -e fail-delete
    mv "$3" "deleted-$3"
    ;;
 *) exit 92 ;;
esac
`
	if err := os.WriteFile(bin, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	return multipass{bin, root}
}

// Direct template tests do not use the host's real admission probes.
func (m multipass) fromImage(ctx context.Context, root string, i *intent, arch string, spec *protocol.Lease) error {
	p := slotSet{bin: m.bin, arch: arch, capacity: func() (int, int, int, error) { return 8, 16384, 16384, nil }, cfg: Config{StateDir: root, Resources: func() Resources { return Resources{} }}, check: func(context.Context, Resources, int) Status { return Status{} }}
	return p.fromImage(ctx, 0, i, spec, nil)
}

func imageSpec(arch string) *protocol.Lease {
	spec := warmSpec(arch)
	return &spec
}

func TestImageBuildOnceAndUseIndependentClones(t *testing.T) {
	ctx := context.Background()
	m := imageDaemon(t)
	b := multipass{m.bin, imageDir(m.dir)}
	var parent, marker string
	for n := range 3 {
		i, err := m.prepare(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := m.fromImage(ctx, m.dir, i, "arm64", imageSpec("arm64")); err != nil {
			t.Fatal(err)
		}
		base, err := b.imageRecord()
		if err != nil {
			t.Fatal(err)
		}
		if !b.isStopped(ctx, base.Name) || base.Marker == i.Marker || i.Marker == marker || i.ParentMarker != "" || i.Launching || i.Lease != "" || m.verify(ctx, i) != nil {
			t.Fatal("expected new unregistered clone with fresh marker and a stopped base")
		}
		if n == 1 && parent != base.Name || n == 2 && parent == base.Name {
			t.Fatal("unexpected template reuse")
		}
		parent, marker = base.Name, i.Marker
		if _, err := m.cleanup(ctx); err != nil || pendingReceipt(m.dir) {
			t.Fatal("unleased VM should be purged without a receipt", err)
		}
		if n == 1 {
			base.Created = time.Now().Add(-8 * 24 * time.Hour)
			if err := store.Save(b.journal(), base); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := purgeImage(ctx, m.dir, m.bin); err != nil || hasImage(m.dir) || pendingReceipt(b.dir) {
		t.Fatal("template purge failed", err)
	}
	log, err := os.ReadFile(filepath.Join(m.dir, "history"))
	if err != nil || strings.Count(string(log), "launch\n") != 2 || strings.Count(string(log), "clone\n") != 3 {
		t.Fatal("wrong number of builds or clones", string(log))
	}
}

func TestImageCrashRecoveryAndOwnership(t *testing.T) {
	for _, point := range []string{"fail-install", "fail-before", "fail-after", "replaced"} {
		t.Run(point, func(t *testing.T) {
			m := imageDaemon(t)
			ctx := context.Background()
			i, err := m.prepare(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(m.dir, point), nil, 0600); err != nil {
				t.Fatal(err)
			}
			err = m.fromImage(ctx, m.dir, i, "x64", imageSpec("x64"))
			if point == "replaced" {
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(m.dir, i.Name, "marker"), []byte("other"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := m.cleanup(ctx); err == nil || !hasJournal(m.dir) {
					t.Fatal("deleted replaced guest")
				}
				return
			}
			if err == nil {
				t.Fatal("failed initialization published usable image")
			}
			if err := recoverImage(ctx, m.dir, m.bin); err != nil {
				t.Fatal(err)
			}
			if hasImage(m.dir) != (point != "fail-install") {
				t.Fatal("wrong template recovery outcome")
			}
			if _, err := m.cleanup(ctx); err != nil || hasJournal(m.dir) || pendingReceipt(m.dir) {
				t.Fatal("interrupted clone not safely discarded", err)
			}
		})
	}
}

func TestImageRefusesCredentialsAndUnpinnedArtifacts(t *testing.T) {
	m := imageDaemon(t)
	ctx := context.Background()
	i, err := m.prepare(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*protocol.Lease){
		func(l *protocol.Lease) { l.ID = "assigned" },
		func(l *protocol.Lease) { l.JITConfig = "must-not-enter-template" },
		func(l *protocol.Lease) { l.Docker = true },
		func(l *protocol.Lease) { l.CPUs = 0 },
		func(l *protocol.Lease) { l.MemoryMiB = 512 },
		func(l *protocol.Lease) { l.RunnerSHA256 = protocol.RunnerSHA256("arm64") },
		func(l *protocol.Lease) { l.RunnerVersion = "9.9.9" },
	} {
		spec := imageSpec("x64")
		mutate(spec)
		if m.fromImage(ctx, m.dir, i, "x64", spec) == nil || hasImage(m.dir) || hasJournal(m.dir) {
			t.Fatal("built an unverified image")
		}
	}
}

func TestImageScripts(t *testing.T) {
	for _, src := range []string{installImageTools, prepareClone, checkReadyGuest} {
		check := exec.Command("bash", "-n")
		check.Stdin = strings.NewReader(src)
		if err := check.Run(); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(prepareClone, guestNetwork) || !strings.Contains(prepareClone, "-u ci pnpm -v") || !strings.Contains(prepareClone, "-u ci node -v") {
		t.Fatal("clone skipped guest checks")
	}
}

// Exercise the real shell control flow. A warning may accompany a completed
// clone, but a crash or an incomplete boot must block the subsequent setup.
func TestImageCloudInitGate(t *testing.T) {
	gate, _, found := strings.Cut(prepareClone, "\nstage=42\n")
	if !found {
		t.Fatal("missing identity gate")
	}
	for _, tc := range []struct {
		name, code, report string
		want               int
	}{
		{"clean", "0", "", 0},
		{"degraded", "2", `{"status":"done","extended_status":"degraded done","errors":[],"recoverable_errors":{"WARNING":["private"]}}`, 0},
		{"crash", "1", `{"status":"done"}`, 41},
		{"fatal", "2", `{"status":"done","errors":["private"]}`, 41},
		{"running", "2", `{"status":"running","errors":[]}`, 41},
		{"unknown", "2", `{}`, 41},
		{"missing", "127", "", 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const fake = `cloud-init() { printf '%s' "$REPORT"; return "$CODE"; }
`
			cmd := exec.Command("bash", "-s")
			cmd.Stdin = strings.NewReader(fake + gate + "\n")
			cmd.Env = append(os.Environ(), "REPORT="+tc.report, "CODE="+tc.code)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.want || strings.Contains(string(out), "private") {
				t.Fatalf("cloud-init gate did not produce safe exit %d: %v", tc.want, err)
			}
		})
	}
}
