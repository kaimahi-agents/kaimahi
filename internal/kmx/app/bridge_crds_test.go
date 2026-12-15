package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/config"
	"github.com/kaimahi-agents/kaimahi/internal/kmx/run"
)

func TestBridgeCRDProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket required")
	}
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("kubectl required")
	}
	names := []string{"agents.core.orka.ai", "tasks.core.orka.ai", "gateways.gateway.orka.ai"}
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(count.Add(1)) - 1
		if n >= 2 {
			t.Error("unexpected later submission")
			w.WriteHeader(500)
			return
		}
		name := names[n]
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "PATCH" || r.URL.Path != crdPath+name || r.URL.RawQuery != "fieldManager=kmx&fieldValidation=Strict" || r.Header.Get("Content-Type") != "application/apply-patch+yaml" || !strings.Contains(string(body), "name: "+name) {
			t.Error("unexpected SSA request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(409)
			fmt.Fprint(w, "private-body")
			return
		}
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":%q,"uid":"one"}}`, name)
	}))
	defer server.Close()
	home := t.TempDir()
	kubeconfig := filepath.Join(home, "config")
	data := `{"apiVersion":"v1","kind":"Config","current-context":"synthetic","contexts":[{"name":"synthetic","context":{"cluster":"synthetic","user":"test"}}],"users":[{"name":"test","user":{}}],"clusters":[{"name":"synthetic","cluster":{"server":"` + server.URL + `"}}]}`
	if err := os.WriteFile(kubeconfig, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	runner := run.Default()
	runner.Context = t.Context()
	runner.Env = []string{"HOME=" + home, "KUBECONFIG=" + kubeconfig, "KUBERC=off", "KUBECTL_KUBERC=false", "NO_PROXY=*"}
	a := &App{Run: runner, Cfg: &config.Config{}}
	a.Cfg.KubeContext = "synthetic"
	var docs string
	for _, name := range names {
		docs += "---\napiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: " + name + "\n"
	}
	err := a.applyBridgeDefinitions([]byte(docs), os.TempDir())
	if err == nil || !strings.Contains(err.Error(), names[1]) || !strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "private-body") || count.Load() != 2 {
		t.Fatalf("unexpected conflict handling after %d requests, %v", count.Load(), err)
	}
}

func TestBridgeCRDRefusal(t *testing.T) {
	for _, name := range []string{"../examples.orka.ai", "examples.orka.ai?force=true", "secrets", "bad.test"} {
		if err := (&crdConnection{}).apply(t.Context(), name, nil); err == nil {
			t.Fatal("invalid target accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := openCRDConnection(ctx, run.Default(), nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}
