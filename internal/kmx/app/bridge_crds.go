package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/run"
	"github.com/kaimahi-agents/kaimahi/internal/kmx/scaffold"
)

const crdPath = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/"

type crdConnection struct {
	applied map[string]string
	cmd     *run.Command
	client  *http.Client
	socket  string
	done    chan error
}

func (c *crdConnection) close() error {
	c.client.CloseIdleConnections()
	_ = run.Terminate(c.cmd)
	<-c.done
	if err := os.Remove(c.socket); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("CRD socket cleanup failed")
	}
	if err := os.Remove(filepath.Dir(c.socket)); err != nil {
		return fmt.Errorf("CRD directory cleanup failed")
	}
	return nil
}

func openCRDConnection(ctx context.Context, runner *run.Runner, args []string, root string) (*crdConnection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(root, "kmx-crd-")
	if err != nil {
		return nil, fmt.Errorf("CRD socket directory unavailable")
	}
	socket := filepath.Join(dir, "api")
	cmd := runner.Command("kubectl", append(args, "proxy", "--unix-socket="+socket, "--accept-hosts=^localhost$",
		"--accept-paths="+`^/apis/apiextensions\.k8s\.io/v1/customresourcedefinitions/[a-z0-9.-]+\.orka\.ai$`,
		"--reject-methods=^(GET|HEAD|POST|PUT|DELETE|OPTIONS|CONNECT|TRACE)$")...)
	if err := cmd.Start(); err != nil {
		_ = os.Remove(dir)
		return nil, fmt.Errorf("CRD channel failed to start")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}, DisableCompression: true}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c := &crdConnection{cmd: cmd, client: client, socket: socket, done: make(chan error, 1)}
	go func() { c.done <- cmd.Wait(); close(c.done) }()
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ready.Done():
			_ = c.close()
			return nil, ready.Err()
		case <-c.done:
			_ = c.close()
			return nil, fmt.Errorf("CRD channel stopped before initialization")
		case <-ticker.C:
			if info, err := os.Lstat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
				return c, nil
			}
		}
	}
}

func (c *crdConnection) apply(ctx context.Context, name string, body []byte) error {
	if scaffold.ValidateObjectName(name) != nil || !strings.HasSuffix(name, ".orka.ai") {
		return fmt.Errorf("unexpected CRD name")
	}
	url := "http://localhost" + crdPath + name + "?fieldManager=kmx&fieldValidation=Strict"
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("invalid CRD request")
	}
	req.Header.Set("Content-Type", "application/apply-patch+yaml")
	req.Header.Set("Accept", "application/json")
	response, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("CRD result unknown, effects retained")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		return fmt.Errorf("CRD apply refused with status %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
	var item struct {
		APIVersion, Kind string
		Metadata         struct {
			Name, UID         string
			DeletionTimestamp *string
		}
	}
	if err != nil || len(raw) > 8<<20 || liveOrkaJSON(raw, &item) != nil || item.APIVersion != "apiextensions.k8s.io/v1" || item.Kind != "CustomResourceDefinition" || item.Metadata.Name != name || item.Metadata.UID == "" || item.Metadata.DeletionTimestamp != nil {
		return fmt.Errorf("CRD response identity mismatch")
	}
	if c.applied != nil {
		if _, ok := c.applied[name]; ok {
			return fmt.Errorf("repeated CRD")
		}
		c.applied[name] = item.Metadata.UID
	}
	return ctx.Err()
}

const bridgeConditions = `go-template={{range .items}}{{.metadata.name}} {{.metadata.uid}} {{if .metadata.deletionTimestamp}}deleting{{else}}live{{end}}{{range .status.conditions}}{{if eq .type "Established"}} {{.status}}{{end}}{{end}}{{"\n"}}{{end}}`

func checkBridgeSet(applied map[string]string, raw []byte) (bool, error) {
	seen := make(map[string]bool, len(applied))
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || len(fields) > 4 {
			return false, fmt.Errorf("malformed CRD observation")
		}
		name := fields[0]
		uid, wanted := applied[name]
		if !wanted {
			continue
		}
		if _, ok := seen[name]; ok || uid == "" || uid != fields[1] || fields[2] != "live" {
			return false, fmt.Errorf("unexpected CRD identity")
		}
		seen[name] = len(fields) == 4 && fields[3] == "True"
	}
	if len(seen) != len(applied) || len(applied) == 0 {
		return false, fmt.Errorf("applied CRD missing")
	}
	for _, ready := range seen {
		if !ready {
			return false, nil
		}
	}
	return true, nil
}
func waitForBridgeSet(ctx context.Context, applied map[string]string, observe func(context.Context) ([]byte, error)) error {
	timeout, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	for {
		if err := timeout.Err(); err != nil {
			return err
		}
		data, err := observe(timeout)
		if cause := timeout.Err(); cause != nil {
			return cause
		}
		if err != nil {
			return err
		}
		ready, err := checkBridgeSet(applied, data)
		if err != nil {
			return err
		}
		if ready {
			return timeout.Err()
		}
		select {
		case <-timeout.Done():
			return timeout.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
