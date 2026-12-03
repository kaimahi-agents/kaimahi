package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"unicode"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/fileaccess"
)

// The compiled catalog independently authorizes node and native install inputs.
//
//go:embed offline_profiles/orka-59703d6e-native-v1.json
var offlineProfileJSON []byte

//go:embed offline_profiles/orka-7916cd1c-native-v1.json
var offlineRestrictedProfileJSON []byte

//go:embed offline_profiles/orka-3cb1f0df-native-v1.json
var offlineCancelProfileJSON []byte

// Offline installs that serve the Orka dashboard: the Task-cancel profile's
// pins with only the controller's web dashboard enabled.
//
//go:embed offline_profiles/orka-3cb1f0df-native-dashboard-v1.json
var offlineDashboardProfileJSON []byte

const offlineJSONLimit = 1 << 20

type offlinePlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}
type offlineKMXIdentity struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
	SHA256   string `json:"sha256"`
	Modified bool   `json:"-"`
}
type offlineFileRow struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type offlineOrkaIdentity struct {
	Mode     string `json:"mode"`
	Identity string `json:"identity"`
}
type offlineNodeRow struct {
	LocalRef       string  `json:"localRef"`
	Repository     string  `json:"repository"`
	IndexPath      *string `json:"indexPath"`
	IndexDigest    *string `json:"indexDigest"`
	ManifestPath   string  `json:"manifestPath"`
	ManifestDigest string  `json:"manifestDigest"`
	ConfigPath     string  `json:"configPath"`
	ConfigDigest   string  `json:"configDigest"`
}
type offlineImageRow struct {
	Component      string  `json:"component"`
	Repository     string  `json:"repository"`
	IndexPath      *string `json:"indexPath"`
	IndexDigest    *string `json:"indexDigest"`
	ManifestPath   string  `json:"manifestPath"`
	ManifestDigest string  `json:"manifestDigest"`
	ConfigPath     string  `json:"configPath"`
	ConfigDigest   string  `json:"configDigest"`
	PullPolicy     string  `json:"pullPolicy"`
}
type offlineManifest struct {
	SchemaVersion string              `json:"schemaVersion"`
	Profile       string              `json:"profile"`
	ProfileSHA256 string              `json:"profileSha256"`
	Platform      offlinePlatform     `json:"platform"`
	KMX           offlineKMXIdentity  `json:"kmx"`
	Orka          offlineOrkaIdentity `json:"orka"`
	Chart         offlineFileRow      `json:"chart"`
	Artifacts     offlineFileRow      `json:"artifacts"`
	Node          offlineNodeRow      `json:"node"`
	Components    map[string]bool     `json:"components"`
	Images        []offlineImageRow   `json:"images"`
}
type offlineNodePin struct {
	ManifestDigest string `json:"manifestDigest"`
	ConfigDigest   string `json:"configDigest"`
}
type offlineProfile struct {
	Profile      string              `json:"profile"`
	Capabilities []string            `json:"capabilities"`
	Orka         offlineOrkaIdentity `json:"orka"`
	Node         struct {
		Repository  string                    `json:"repository"`
		IndexDigest string                    `json:"indexDigest"`
		Platforms   map[string]offlineNodePin `json:"platforms"`
	} `json:"node"`
	Install *offlineInstallProfile `json:"install"`
}

// All fields stay private and are frozen before external tools run. No layer or
// archive layers or caller-selected catalog survive here; install retains only
// verified chart/values and validated image identities, never rendered Secrets.
type offlineNodeBundle struct {
	node     offlineNodeRow
	platform offlinePlatform
	diffIDs  []string
	install  *offlineInstallBundle
}

func offlineHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func offlineHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func offlineDigest(s string) bool {
	return strings.HasPrefix(s, "sha256:") && offlineHex(strings.TrimPrefix(s, "sha256:"), 64)
}
func offlinePath(s string) bool {
	return fs.ValidPath(s) && s != "." && !strings.ContainsAny(s, "\\:") && strings.IndexFunc(s, unicode.IsControl) < 0
}

// The token walk catches duplicate keys at every depth, including unknown OCI
// metadata. Open JSON also rejects aliases of decoded struct fields, but keeps
// dictionary keys case-sensitive. Closed shape checking requires exact case,
// presence and nulls; DisallowUnknownFields alone does not enforce those.
func offlineJSON(raw []byte, out any, closed bool) error {
	if len(raw) > offlineJSONLimit {
		return fmt.Errorf("JSON exceeds 1 MiB")
	}
	return unambiguousJSON(raw, out, closed, 1024)
}

// liveOrkaJSON relies on orkaCapture's response bound rather than imposing the
// smaller offline file and container-entry limits on Kubernetes objects.
func liveOrkaJSON(raw []byte, out any) error {
	return unambiguousJSON(raw, out, false, 0)
}

func unambiguousJSON(raw []byte, out any, closed bool, maxContainerValues int) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var t reflect.Type
	if !closed {
		t = reflect.TypeOf(out).Elem()
	}
	if err := offlineJSONValue(dec, 0, t, maxContainerValues); err != nil {
		return fmt.Errorf("invalid or duplicate JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	if closed {
		var value any
		if json.Unmarshal(raw, &value) != nil || !offlineShape(value, reflect.TypeOf(out).Elem()) {
			return fmt.Errorf("JSON fields must have the complete closed shape")
		}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("invalid JSON types")
	}
	return nil
}
func offlineJSONValue(dec *json.Decoder, depth int, t reflect.Type, maxContainerValues int) error {
	if depth > 64 {
		return fmt.Errorf("JSON nesting")
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	keys := map[string]bool{}
	count := 0
	for dec.More() {
		count++
		if maxContainerValues > 0 && count > maxContainerValues {
			return fmt.Errorf("JSON count")
		}
		var child reflect.Type
		if delim == '[' && t != nil && t.Kind() == reflect.Slice {
			child = t.Elem()
		}
		if delim == '{' {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			name, child = offlineJSONField(t, name)
			if !ok || keys[name] {
				return fmt.Errorf("JSON key")
			}
			keys[name] = true
		}
		if err := offlineJSONValue(dec, depth+1, child, maxContainerValues); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil {
		return err
	}
	if delim == '{' && end != json.Delim('}') || delim == '[' && end != json.Delim(']') {
		return fmt.Errorf("JSON delimiter")
	}
	return nil
}

// These private decode types have ordinary fields, not promoted embedded fields.
// EqualFold includes the Unicode simple folding used by encoding/json.
func offlineJSONField(t reflect.Type, name string) (string, reflect.Type) {
	if t == nil {
		return name, nil
	}
	if t.Kind() == reflect.Map {
		return name, t.Elem()
	}
	var matched reflect.Type
	canonical := name
	if t.Kind() == reflect.Struct {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if key == "-" {
				continue
			}
			if key == "" {
				key = f.Name
			}
			if key == name {
				return key, f.Type
			}
			if matched == nil && strings.EqualFold(key, name) {
				canonical, matched = key, f.Type
			}
		}
	}
	return canonical, matched
}

func offlineShape(value any, t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		return value == nil || offlineShape(value, t.Elem())
	}
	if value == nil {
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := value.(map[string]any)
		if !ok {
			return false
		}
		count := 0
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name := f.Tag.Get("json")
			if name == "-" {
				continue
			}
			count++
			v, ok := obj[name]
			if !ok || !offlineShape(v, f.Type) {
				return false
			}
		}
		return len(obj) == count
	case reflect.Map:
		obj, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for _, v := range obj {
			if !offlineShape(v, t.Elem()) {
				return false
			}
		}
		return true
	case reflect.Slice:
		list, ok := value.([]any)
		if !ok {
			return false
		}
		for _, v := range list {
			if !offlineShape(v, t.Elem()) {
				return false
			}
		}
		return true
	}
	return true // Unmarshal enforces primitive types after exact field checking.
}

func readOfflineFile(root *fileaccess.Directory, path string) ([]byte, error) {
	return readOfflineBounded(root, path, offlineJSONLimit)
}
func readOfflineBounded(root *fileaccess.Directory, path string, limit int64) ([]byte, error) {
	if !offlinePath(path) {
		return nil, fmt.Errorf("invalid relative path %q", path)
	}
	ctx := context.Background()
	parent := root
	parts := strings.Split(path, "/")
	for _, part := range parts[:len(parts)-1] {
		next, err := fileaccess.OpenDirectoryAt(ctx, parent, part)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", path, err)
		}
		defer next.Close()
		parent = next
	}
	f, err := fileaccess.OpenRegularAt(ctx, parent, parts[len(parts)-1])
	if err != nil {
		return nil, fmt.Errorf("%q: %w", path, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%q: %w", path, err)
	}
	if int64(len(raw)) > limit {
		if limit == offlineJSONLimit {
			return nil, fmt.Errorf("%q exceeds 1 MiB", path)
		}
		return nil, fmt.Errorf("%q exceeds artifact limit", path)
	}
	return raw, nil
}

func loadOfflineNodeBundle(dir string, identity offlineKMXIdentity) (*offlineNodeBundle, error) {
	return loadOfflineBundle(dir, identity, false)
}
func loadOfflineInstallBundle(dir string, identity offlineKMXIdentity) (*offlineNodeBundle, error) {
	return loadOfflineBundle(dir, identity, true)
}
func loadOfflineBundle(dir string, identity offlineKMXIdentity, install bool) (*offlineNodeBundle, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("offline bundles require native Linux")
	}
	if identity.Modified || identity.Version == "" || identity.Version == "unknown" || identity.Version == "(devel)" || !offlineHex(identity.Revision, 40) || !offlineHex(identity.SHA256, 64) {
		return nil, fmt.Errorf("offline bundle requires a known clean kmx version, revision and executable hash")
	}
	path, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return nil, err
	}
	root, err := fileaccess.OpenDirectory(context.Background(), path)
	if err != nil {
		return nil, fmt.Errorf("offline bundle directory: %w", err)
	}
	defer root.Close()
	raw, err := readOfflineFile(root, "install.json")
	if err != nil {
		return nil, err
	}
	var m offlineManifest
	if err := offlineJSON(raw, &m, true); err != nil {
		return nil, fmt.Errorf("install.json: %w", err)
	}
	var profileJSON []byte
	switch m.Profile {
	case "orka-59703d6e-native/v1":
		profileJSON = offlineProfileJSON
	case "orka-7916cd1c-native/v1":
		profileJSON = offlineRestrictedProfileJSON
	case "orka-3cb1f0df-native/v1":
		profileJSON = offlineCancelProfileJSON
	case "orka-3cb1f0df-native-dashboard/v1":
		profileJSON = offlineDashboardProfileJSON
	default:
		return nil, fmt.Errorf("offline schema, profile hash or source identity is not supported")
	}
	var p offlineProfile
	if err := offlineJSON(profileJSON, &p, false); err != nil {
		return nil, fmt.Errorf("embedded offline profile: %w", err)
	}
	if m.SchemaVersion != "kmx-offline/v1" || m.Profile != p.Profile || m.ProfileSHA256 != offlineHash(profileJSON) || m.Orka != p.Orka {
		return nil, fmt.Errorf("offline schema, profile hash or source identity is not supported")
	}
	if m.Platform.OS != "linux" || m.Platform.Architecture != runtime.GOARCH {
		return nil, fmt.Errorf("offline bundle platform must match native Linux/%s", runtime.GOARCH)
	}
	pin, ok := p.Node.Platforms[m.Platform.Architecture]
	if !ok {
		return nil, fmt.Errorf("unsupported offline node platform")
	}
	if m.KMX != identity {
		return nil, fmt.Errorf("offline kmx version, revision or executable hash mismatch")
	}
	if err := validateOfflineShape(m, offlineDashboard(p, m.Platform.Architecture)); err != nil {
		return nil, err
	}
	n := m.Node
	if n.Repository != p.Node.Repository || n.IndexDigest == nil || *n.IndexDigest != p.Node.IndexDigest || n.ManifestDigest != pin.ManifestDigest || n.ConfigDigest != pin.ConfigDigest {
		return nil, fmt.Errorf("node identities do not equal the compiled offline profile")
	}
	if n.LocalRef != "kindest/node:bridge-"+n.ManifestDigest[7:23]+"-"+m.Platform.Architecture {
		return nil, fmt.Errorf("node localRef does not match the pinned platform child")
	}
	index, err := readOfflineFile(root, *n.IndexPath)
	if err != nil {
		return nil, fmt.Errorf("node index: %w", err)
	}
	manifest, err := readOfflineFile(root, n.ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("node manifest: %w", err)
	}
	config, err := readOfflineFile(root, n.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("node config: %w", err)
	}
	diffIDs, err := validateOfflineOCI(n, m.Platform, index, manifest, config)
	if err != nil {
		return nil, fmt.Errorf("node evidence: %w", err)
	}
	bundle := &offlineNodeBundle{node: n, platform: m.Platform, diffIDs: diffIDs}
	if install {
		bundle.install, err = loadOfflineInstall(root, m, p)
		if err != nil {
			return nil, err
		}
	}
	return bundle, nil
}

// The compiled profile alone decides whether the dashboard is served; the
// manifest must state the same, never infer or enable it.
func offlineDashboard(p offlineProfile, arch string) bool {
	return p.Install != nil && p.Install.Values[arch].Controller.Dashboard.Enabled
}

func validateOfflineShape(m offlineManifest, dashboard bool) error {
	for _, f := range []offlineFileRow{m.Chart, m.Artifacts} {
		if !offlinePath(f.Path) || !offlineHex(f.SHA256, 64) {
			return fmt.Errorf("invalid chart/artifacts path or sha256")
		}
	}
	enabled := strings.Fields("controller ai-worker general-worker publisher session-loader scm-egress-proxy store")
	disabled := strings.Fields("acp-codex-runtime acp-claude-runtime acp-copilot-runtime acp-opencode-runtime provider-proxy toolboxes execution-workspace-dispatch substrate-mcp-tools connectors agent-hosts ingress")
	if dashboard {
		enabled = append(enabled, "dashboard")
	} else {
		disabled = append(disabled, "dashboard")
	}
	if len(m.Components) != len(enabled)+len(disabled) {
		return fmt.Errorf("components must contain the complete fixed map")
	}
	for _, list := range []struct {
		names []string
		value bool
	}{{enabled, true}, {disabled, false}} {
		for _, name := range list.names {
			v, ok := m.Components[name]
			if !ok || v != list.value {
				return fmt.Errorf("unsupported component %s", name)
			}
		}
	}
	repos := map[string]string{"controller": "ghcr.io/orka-agents/orka", "ai-worker": "ghcr.io/orka-agents/orka/ai-worker", "general-worker": "ghcr.io/orka-agents/orka/general-worker", "publisher": "ghcr.io/orka-agents/orka/workspace-publisher", "session-loader": "docker.io/library/busybox"}
	if len(m.Images) != 5 {
		return fmt.Errorf("images must contain exactly five enabled components")
	}
	for _, row := range m.Images {
		if repos[row.Component] == "" || repos[row.Component] != row.Repository || row.PullPolicy != "IfNotPresent" {
			return fmt.Errorf("unsupported or duplicate image component/repository/policy")
		}
		delete(repos, row.Component)
		if err := validateOfflinePaths(row.IndexPath, row.IndexDigest, row.ManifestPath, row.ManifestDigest, row.ConfigPath, row.ConfigDigest); err != nil {
			return fmt.Errorf("image %s: %w", row.Component, err)
		}
	}
	return validateOfflinePaths(m.Node.IndexPath, m.Node.IndexDigest, m.Node.ManifestPath, m.Node.ManifestDigest, m.Node.ConfigPath, m.Node.ConfigDigest)
}
func validateOfflinePaths(ip, id *string, mp, md, cp, cd string) error {
	if (ip == nil) != (id == nil) || ip != nil && (!offlinePath(*ip) || !offlineDigest(*id)) || !offlinePath(mp) || !offlinePath(cp) || !offlineDigest(md) || !offlineDigest(cd) {
		return fmt.Errorf("invalid OCI paths, digests or index null pairing")
	}
	return nil
}

type offlineDescriptor struct {
	MediaType string                                     `json:"mediaType"`
	Digest    string                                     `json:"digest"`
	Size      int64                                      `json:"size"`
	Platform  struct{ OS, Architecture, Variant string } `json:"platform"`
}

func validateOfflineOCI(n offlineNodeRow, p offlinePlatform, index, manifest, config []byte) ([]string, error) {
	if "sha256:"+offlineHash(manifest) != n.ManifestDigest || "sha256:"+offlineHash(config) != n.ConfigDigest {
		return nil, fmt.Errorf("manifest/config bytes differ from pinned digests")
	}
	var m struct {
		SchemaVersion int
		MediaType     string
		Config        offlineDescriptor
	}
	var c struct {
		OS, Architecture string
		RootFS           struct {
			Type    string
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if offlineJSON(manifest, &m, false) != nil || offlineJSON(config, &c, false) != nil {
		return nil, fmt.Errorf("malformed manifest/config JSON")
	}
	if m.SchemaVersion != 2 || m.MediaType != "application/vnd.oci.image.manifest.v1+json" && m.MediaType != "application/vnd.docker.distribution.manifest.v2+json" || m.Config.Digest != n.ConfigDigest || m.Config.Size != int64(len(config)) {
		return nil, fmt.Errorf("config descriptor digest/size or manifest type mismatch")
	}
	if c.OS != p.OS || c.Architecture != p.Architecture || c.RootFS.Type != "layers" || len(c.RootFS.DiffIDs) == 0 {
		return nil, fmt.Errorf("config platform/rootfs mismatch")
	}
	for _, id := range c.RootFS.DiffIDs {
		if !offlineDigest(id) {
			return nil, fmt.Errorf("invalid rootfs diff ID")
		}
	}
	if n.IndexDigest != nil {
		if "sha256:"+offlineHash(index) != *n.IndexDigest {
			return nil, fmt.Errorf("index bytes differ from pinned digest")
		}
		var idx struct {
			SchemaVersion int
			MediaType     string
			Manifests     []offlineDescriptor
		}
		if offlineJSON(index, &idx, false) != nil || idx.SchemaVersion != 2 || idx.MediaType != "application/vnd.oci.image.index.v1+json" && idx.MediaType != "application/vnd.docker.distribution.manifest.list.v2+json" {
			return nil, fmt.Errorf("invalid index JSON/type")
		}
		matches := 0
		for _, d := range idx.Manifests {
			variant := d.Platform.Variant
			if d.Platform.OS != p.OS || d.Platform.Architecture != p.Architecture || !(variant == "" || p.Architecture == "arm64" && variant == "v8") {
				continue
			}
			matches++
			if d.Digest != n.ManifestDigest || d.Size != int64(len(manifest)) || d.MediaType != m.MediaType {
				return nil, fmt.Errorf("index child membership/size/type mismatch")
			}
		}
		if matches != 1 {
			return nil, fmt.Errorf("index must select exactly one native platform child")
		}
	}
	return c.RootFS.DiffIDs, nil
}

// OCI repositories are fixed by the catalog/schema; this pattern is only for
// engine-returned container names, never a way to authorize another image.
var offlineContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
