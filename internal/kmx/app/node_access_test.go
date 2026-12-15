package app

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/config"
	"github.com/kaimahi-agents/kaimahi/internal/kmx/guard"
)

type testBridgeIdentity struct{}

func (testBridgeIdentity) MatchesNode(name, machine string) bool {
	return name == "bridge-test" && machine == "owned"
}

func TestBridgeInventory(t *testing.T) {
	row := `{"metadata":{"name":"bridge-test","uid":"one"},"status":{"nodeInfo":{"machineID":"owned","operatingSystem":"linux","architecture":"` + runtime.GOARCH + `"},"conditions":[{"type":"Ready","status":"True"}]}}`
	raw := `{"kind":"NodeList","apiVersion":"v1","items":[` + row + `]}`
	check := func(raw string, operation bridgeNodeOperation) error {
		var list installNodeList
		if err := offlineJSON([]byte(raw), &list, false); err != nil {
			return err
		}
		return validateBridgeNode(testBridgeIdentity{}, list, operation)
	}
	cordon := func(view string) string {
		return strings.ReplaceAll(view, `"status":{`, `"spec":{"unschedulable":true},"status":{`)
	}
	cordoned := cordon(raw)
	if check(cordoned, bridgeSchedule) == nil {
		t.Fatal("cordoned node allowed for scheduling")
	}
	if err := check(cordoned, bridgeDisconnect); err != nil {
		t.Fatalf("cordon blocked cleanup on an owned Ready node: %v", err)
	}
	for _, operation := range []bridgeNodeOperation{bridgeSchedule, bridgeDisconnect} {
		if err := check(raw, operation); err != nil {
			t.Fatal(err)
		}
	}
	for name, pair := range map[string][2]string{
		"node":            {"bridge-test", "renamed"},
		"machine":         {"owned", "replaced"},
		"arch":            {runtime.GOARCH, "foreign"},
		"deleting":        {`"uid":`, `"deletionTimestamp":"now","uid":`},
		"ready":           {"True", "Unknown"},
		"missing uid":     {`"uid":"one"`, `"uid":""`},
		"missing ready":   {"Ready", "Missing"},
		"duplicate ready": {`"conditions":[`, `"conditions":[{"type":"Ready","status":"True"},`},
		"additional":      {row, row + "," + row},
		"empty":           {row, ""},
		"truncated":       {`"items"`, `"metadata":{"continue":"more"},"items"`},
	} {
		modified := strings.Replace(raw, pair[0], pair[1], 1)
		for _, operation := range []bridgeNodeOperation{bridgeSchedule, bridgeDisconnect} {
			if check(modified, operation) == nil {
				t.Errorf("accepted %s for operation %d", name, operation)
			}
		}
		if check(cordon(modified), bridgeDisconnect) == nil {
			t.Errorf("accepted %s during cordoned cleanup", name)
		}
	}
}

func TestBridgeRefusesSelectorFallback(t *testing.T) {
	t.Setenv(bridgeSelector, "/tmp/substitute")
	a := New(&config.Config{KubeContext: "kind-test", ContextSource: config.SourceFlag, KindCluster: "test", ContainerEngine: "docker"})
	t.Setenv("PATH", t.TempDir())
	if _, err := a.offlineTarget(); err == nil || !strings.Contains(err.Error(), "unverified Bridge") {
		t.Fatal("expected descriptor refusal before Docker")
	}
	for _, err := range []error{a.Up("cluster"), a.Down(), a.OrkaInstall(OrkaOptions{}), a.UpWithOptions(UpOptions{Step: "cluster", CredentialMount: "bad", OfflineBundle: "bundle"})} {
		if err != errInvalidGuest {
			t.Fatalf("mutating operation reached another backend: %v", err)
		}
	}
}

func TestBridgeNodeCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub executables")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	fakeTool(t, dir, "k3s", `echo "$*"`)
	fakeTool(t, dir, "docker", `echo "$*"`)
	a := New(&config.Config{ContainerEngine: "docker"})
	host := k3sNode{a, "bridge-test"}
	if _, err := host.inspectImage("unowned", "fixture"); err == nil {
		t.Fatal("foreign node")
	}
	if _, _, err := host.processes("unowned"); err == nil {
		t.Fatal("foreign process inventory")
	}
	raw, err := host.inspectImage("bridge-test", "pinned")
	prefix := "crictl --runtime-endpoint unix:///run/k3s/containerd/containerd.sock --image-endpoint unix:///run/k3s/containerd/containerd.sock "
	if err != nil || string(raw) != prefix+"inspecti -o json pinned\n" {
		t.Fatalf("wrong image command: %v", err)
	}
	raw, running, err := host.processes("bridge-test")
	if err != nil || !running || string(raw) != prefix+"ps -a -o json\n" {
		t.Fatalf("wrong process inventory: %v", err)
	}
	raw, err = nodeAccessFor(a).inspectImage("kind-control-plane", "pinned")
	if err != nil || string(raw) != "exec kind-control-plane crictl --runtime-endpoint unix:///run/containerd/containerd.sock --image-endpoint unix:///run/containerd/containerd.sock inspecti -o json pinned\n" {
		t.Fatalf("changed kind command: %v", err)
	}
}

func TestBridgeCredentialMount(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub executables")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	flag := filepath.Join(dir, "unexpected")
	t.Setenv("BRIDGE_DENIED", flag)
	fakeTool(t, dir, "docker", `: > "$BRIDGE_DENIED"; exit 1`)
	fakeTool(t, dir, "kind", `: > "$BRIDGE_DENIED"; exit 1`)
	fakeTool(t, dir, "findmnt", `case "$*" in
        "-rn -M /run/bridge/credentials -o FSTYPE,OPTIONS") echo tmpfs rw,nodev,nosuid,noexec;;
        "-rn -R -M /run/bridge/credentials -o TARGET,FSTYPE,FSROOT,OPTIONS") echo "$MOUNT_VIEW";;
        *) exit 1;;
    esac`)
	fakeTool(t, dir, "stat", `case "$*" in
        *" /run/bridge/credentials") echo "directory:0:65532:750:17:2";;
        *" /run/bridge"|*" /run") echo "directory:0:0:755:1:1";;
        *) exit 1;;
    esac`)
	a := New(&config.Config{})
	a.bridgeHost = &guard.BridgeHost{}
	want := "/run/bridge/credentials tmpfs / rw,nosuid,nodev,noexec"
	t.Setenv("MOUNT_VIEW", want)
	if err := a.checkModelNodeMounts(); err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"", want + ",ro", want + ",dev", want + ",suid", want + ",exec", want + "\n" + want, strings.Replace(want, "tmpfs", "ext4", 1), strings.Replace(want, " / ", " /sub ", 1), strings.Replace(want, "nodev", "dev", 1), strings.Replace(want, "rw", "ro", 1)} {
		t.Setenv("MOUNT_VIEW", view)
		if a.checkModelNodeMounts() == nil {
			t.Fatal("accepted an unsafe or nested mount")
		}
	}
	if _, err := os.Stat(flag); !os.IsNotExist(err) {
		t.Fatal("host mount reached kind or Docker")
	}
}

func (testBridgeIdentity) MatchesConnection(server string, ca []byte) bool {
	return server == "https://127.0.0.1:6443" && string(ca) == "fixture"
}

func TestBridgeConnection(t *testing.T) {
	cfg, err := guard.ParseKubeconfig([]byte(`{"current-context":"selected","contexts":[{"name":"selected","context":{"cluster":"default"}}],"clusters":[{"name":"default","cluster":{"server":"https://127.0.0.1:6443"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	expected := offlineClusterConnection{Server: "https://127.0.0.1:6443", CAData: "Zml4dHVyZQ=="}
	if err = verifyBridgeConnection(testBridgeIdentity{}, "selected", cfg, expected); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*offlineClusterConnection){
		"server": func(c *offlineClusterConnection) { c.Server = "https://remote.invalid:6443" },
		"skip":   func(c *offlineClusterConnection) { c.Insecure = true },
		"proxy":  func(c *offlineClusterConnection) { c.ProxyURL = "https://example.invalid" },
		"file":   func(c *offlineClusterConnection) { c.CAFile = "/tmp/other" },
		"SNI":    func(c *offlineClusterConnection) { c.TLSServerName = "other" },
		"empty":  func(c *offlineClusterConnection) { c.CAData = "" },
		"wrong":  func(c *offlineClusterConnection) { c.CAData = "d3Jvbmc=" },
	} {
		c := expected
		mutate(&c)
		if verifyBridgeConnection(testBridgeIdentity{}, "selected", cfg, c) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if verifyBridgeConnection(testBridgeIdentity{}, "different", cfg, expected) == nil {
		t.Fatal("accepted mismatched context")
	}
	cfg.Contexts[0].Context.Cluster = "other"
	if verifyBridgeConnection(testBridgeIdentity{}, "selected", cfg, expected) == nil {
		t.Fatal("accepted mismatched cluster")
	}
}

func TestBridgeReadinessPhase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX stub executables")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	fakeTool(t, dir, "kubectl", `case "$*" in
		"--context selected get --raw=/readyz") echo "$READINESS";;
		"--context selected -n kube-system rollout status deployment/coredns --timeout=120s") : > "$DNS_MARKER"; exit "$DNS_EXIT";;
		*) exit 2;;
	esac`)
	for _, tc := range []struct {
		name, readiness, dnsExit      string
		prepare, wantDNS, wantFailure bool
	}{
		{"cluster", "ok", "0", false, true, false},
		{"cluster-dns-failed", "ok", "1", false, true, true},
		{"cluster-api-failed", "unavailable", "0", false, false, true},
		{"node", "ok", "1", true, false, false},
		{"node-api-failed", "unavailable", "0", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(dir, tc.name)
			t.Setenv("DNS_MARKER", marker)
			t.Setenv("DNS_EXIT", tc.dnsExit)
			t.Setenv("READINESS", tc.readiness)
			var events []string
			a := New(&config.Config{KubeContext: "selected"}).WithProvisioningProgress(func(label, status string, cause error) {
				if MachineProvisioningStage("cluster.up", label) != "cluster" || (cause != nil) != (status == "failed") {
					t.Fatalf("unexpected Bridge event %q %q %v", label, status, cause)
				}
				events = append(events, status)
			})
			a.Err = io.Discard
			err := verifyBridgeServices(a, tc.prepare)
			want := "active,done"
			if tc.wantFailure {
				want = "active,failed"
			}
			if (err != nil) != tc.wantFailure || strings.Join(events, ",") != want {
				t.Fatalf("events %v, error %v", events, err)
			}
			if _, err := os.Stat(marker); (tc.wantDNS && err != nil) || (!tc.wantDNS && !os.IsNotExist(err)) {
				t.Fatalf("wrong DNS verification, expected %t: %v", tc.wantDNS, err)
			}
		})
	}
}
