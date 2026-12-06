package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const isolatedOwnerLabel = "zamazka.first-run-test"

// Override Docker CLI proxy defaults without importing any host values.
func isolatedContainerEnv() []string {
	return []string{
		"PATH=", "HTTP_PROXY=", "http_proxy=", "HTTPS_PROXY=", "https_proxy=",
		"FTP_PROXY=", "ftp_proxy=", "ALL_PROXY=", "all_proxy=", "NO_PROXY=", "no_proxy=",
	}
}

// This is the 5.1 harness smoke test, not the first-run/SQLite scenario (5.2).
// Run from the repository root:
// ZAMAZKA_ISOLATED_TEST=1 go test ./cmd/zamazka -run '^TestFirstRunIsolationHarness$' -count=1 -v
func TestFirstRunIsolationHarness(t *testing.T) {
	if os.Getenv("ZAMAZKA_ISOLATED_TEST") != "1" {
		t.Skip("set ZAMAZKA_ISOLATED_TEST=1 to enable the Docker isolation harness")
	}

	sandbox := newFirstRunSandbox(t, "--example-config")
	sandbox.start(t)
	sandbox.wait(t, 15*time.Second)
	stdout, stderr := sandbox.output(t)
	if !strings.Contains(stdout, "[qbittorrent]") || !strings.Contains(stdout, "CHANGE_ME") {
		t.Fatalf("the real binary did not print its example configuration:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if stderr != "" {
		t.Fatalf("example configuration wrote unexpected stderr: %s", stderr)
	}
}

// A fresh sandbox can also launch the ordinary binary (no arguments). Its
// writable, initially empty /work is retained until cleanup.
type firstRunSandbox struct {
	docker    string
	container string
	owner     string
}

func newFirstRunSandbox(t *testing.T, args ...string) *firstRunSandbox {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatalf("isolated test explicitly enabled, but Docker CLI is unavailable: %v", err)
	}
	s := &firstRunSandbox{docker: docker}
	version := strings.Fields(string(s.command(t, nil, "version", "--format", "{{.Server.Os}} {{.Server.Arch}}")))
	if len(version) != 2 || version[0] != "linux" {
		t.Fatalf("a Linux Docker daemon is required, got %q", version)
	}
	arch := version[1]
	// Docker's server API uses Go architecture names; also accept the names
	// exposed by some engines' architecture reporting.
	switch arch {
	case "aarch64":
		arch = "arm64"
	case "x86_64":
		arch = "amd64"
	}
	if arch != "amd64" && arch != "arm64" {
		t.Fatalf("unsupported Docker engine architecture %q", arch)
	}

	dir := t.TempDir()
	binary := filepath.Join(dir, "zamazka")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	//nolint:gosec // G204: test harness builds the local package into t.TempDir()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	build.Env = isolatedBuildEnv(arch)
	build.WaitDelay = 2 * time.Second
	if output, buildErr := build.CombinedOutput(); buildErr != nil {
		t.Fatalf("build Linux binary: %v\n%s", buildErr, output)
	}

	rootfs := filepath.Join(dir, "rootfs.tar")
	writeIsolatedRootFS(t, rootfs, binary)
	verifyIsolatedRootFS(t, rootfs)

	var token [16]byte
	if _, randErr := rand.Read(token[:]); randErr != nil {
		t.Fatal(randErr)
	}
	s.owner = hex.EncodeToString(token[:])
	image := "zamazka-first-run-test:" + s.owner
	s.container = "zamazka-first-run-test-" + s.owner
	// Register before creating resources: a timed-out CLI can still have
	// created its resource in the daemon. Ownership is checked before deletion.
	t.Cleanup(func() { s.removeOwned(t, "image", image) })
	t.Cleanup(func() { s.removeOwned(t, "container", s.container) })
	//nolint:gosec // G304: rootfs is created inside t.TempDir()
	input, err := os.Open(rootfs)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	s.command(t, input, "import", "--platform", "linux/"+arch,
		"--change", "ENV PATH=", "--change", "LABEL "+isolatedOwnerLabel+"="+s.owner,
		"-", image)
	create := []string{"create", "--name", s.container,
		"--label", isolatedOwnerLabel + "=" + s.owner,
		"--network", "none", "--ipc", "private", "--init=false", "--workdir", "/work",
		"--log-driver", "local",
		"--hostname", "isolated-first-run", "--entrypoint", "/zamazka"}
	for _, entry := range isolatedContainerEnv() {
		create = append(create, "--env", entry)
	}
	create = append(create, image)
	create = append(create, args...)
	s.command(t, nil, create...)
	s.verifyBeforeStart(t, args)
	return s
}

func isolatedBuildEnv(arch string) []string {
	overrides := []string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=0", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOAMD64=v1", "GOARM64=v8.0"}
	env := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		replaced := false
		for _, override := range overrides {
			if strings.HasPrefix(override, name+"=") {
				replaced = true
				break
			}
		}
		if !replaced {
			env = append(env, entry)
		}
	}
	return append(env, overrides...)
}

func writeIsolatedRootFS(t *testing.T, destination, binary string) {
	t.Helper()
	//nolint:gosec // G304: destination is inside t.TempDir()
	file, err := os.Create(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	writer := tar.NewWriter(file)
	if hdrErr := writer.WriteHeader(&tar.Header{Name: "work/", Typeflag: tar.TypeDir, Mode: 0755}); hdrErr != nil {
		t.Fatal(hdrErr)
	}
	//nolint:gosec // G304: binary is built into t.TempDir()
	input, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	info, err := input.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteHeader(&tar.Header{Name: "zamazka", Typeflag: tar.TypeReg, Mode: 0755, Size: info.Size()}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(writer, input); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
}

func verifyIsolatedRootFS(t *testing.T, archive string) {
	t.Helper()
	//nolint:gosec // G304: archive is created inside t.TempDir()
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	reader := tar.NewReader(file)
	var names []string
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
		switch header.Name {
		case "work/":
			if header.Typeflag != tar.TypeDir || header.Size != 0 {
				t.Fatal("working directory must be an empty real directory")
			}
		case "zamazka":
			if header.Typeflag != tar.TypeReg || header.Mode != 0755 {
				t.Fatal("binary must be a regular executable, not a link")
			}
		default:
			t.Fatalf("unexpected rootfs entry %q", header.Name)
		}
	}
	if !slices.Equal(names, []string{"work/", "zamazka"}) {
		t.Fatalf("rootfs must contain only the binary and empty cwd: %q", names)
	}
	// Exact inventory excludes /config/config.toml, /work/config, /work/data,
	// every host configuration file, and every executable other than zamazka.
}

type inspectedContainer struct {
	Path   string
	Args   []string
	Config struct {
		Env        []string
		WorkingDir string
		Volumes    map[string]json.RawMessage
	}
	HostConfig struct {
		NetworkMode string
		PidMode     string
		IpcMode     string
		Privileged  bool
		Init        *bool
		Binds       []string
		Mounts      []json.RawMessage
		Tmpfs       map[string]string
		VolumesFrom []string
	}
	Mounts []json.RawMessage
	State  struct {
		Status  string
		Running bool
		Pid     int
	}
}

func (s *firstRunSandbox) verifyBeforeStart(t *testing.T, args []string) {
	t.Helper()
	var objects []inspectedContainer
	if err := json.Unmarshal(s.command(t, nil, "inspect", "--type", "container", s.container), &objects); err != nil {
		t.Fatal(err)
	}
	if len(objects) != 1 {
		t.Fatalf("expected one isolated container, got %d", len(objects))
	}
	c := objects[0]
	verifyContainerConfig(t, &c, args)
	verifyContainerIsolation(t, &c)
	// Docker 'none' creates a separate network namespace with only loopback,
	// not the host's or another container's localhost. Private PID namespace,
	// no init/entrypoint wrapper, no pre-existing processes, and the sole ELF
	// executable prove that nothing can serve localhost:8080 before launch.
}

func verifyContainerConfig(t *testing.T, c *inspectedContainer, args []string) {
	t.Helper()
	if c.Path != "/zamazka" || !slices.Equal(c.Args, args) || c.Config.WorkingDir != "/work" {
		t.Fatalf("unexpected container command or cwd: %s %q in %s", c.Path, c.Args, c.Config.WorkingDir)
	}
	expectedEnv := isolatedContainerEnv()
	slices.Sort(expectedEnv)
	slices.Sort(c.Config.Env)
	if !slices.Equal(c.Config.Env, expectedEnv) {
		t.Fatal("container environment must contain only PATH and proxy variables, all explicitly empty")
	}
}

func verifyContainerIsolation(t *testing.T, c *inspectedContainer) {
	t.Helper()
	h := c.HostConfig
	if len(c.Config.Volumes)+len(c.Mounts)+len(h.Binds)+len(h.Mounts)+len(h.Tmpfs)+len(h.VolumesFrom) != 0 {
		t.Fatal("container must not mount host files, volumes, or another container's data")
	}
	if h.NetworkMode != "none" || h.PidMode != "" || h.IpcMode != "private" || h.Privileged || h.Init == nil || *h.Init {
		t.Fatalf("container namespaces are not private: %+v", h)
	}
	if c.State.Status != "created" || c.State.Running || c.State.Pid != 0 {
		t.Fatalf("container already has a process before the prerequisites were checked: %+v", c.State)
	}
}

func (s *firstRunSandbox) command(t *testing.T, input io.Reader, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	//nolint:gosec // G204: test harness invokes resolved docker binary with controlled arguments
	cmd := exec.CommandContext(ctx, s.docker, args...)
	cmd.Stdin = input
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return output
}

func (s *firstRunSandbox) removeOwned(t *testing.T, kind, name string) {
	t.Helper()
	// Cleanup must survive a canceled test context, but must never hang.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	//nolint:gosec // G204: test harness inspects owned docker resource by generated name
	inspect := exec.CommandContext(ctx, s.docker, "inspect", "--type", kind, "--format", "{{.Id}} {{index .Config.Labels \""+isolatedOwnerLabel+"\"}}", name)
	inspect.WaitDelay = 2 * time.Second
	output, err := inspect.CombinedOutput()
	if err != nil {
		if strings.Contains(string(output), "No such image") || strings.Contains(string(output), "No such container") || strings.Contains(string(output), "No such object") {
			return
		}
		t.Errorf("inspect owned %s during cleanup: %v\n%s", kind, err, output)
		return
	}
	fields := strings.Fields(string(output))
	if len(fields) != 2 || fields[1] != s.owner {
		t.Errorf("refusing to delete %s %q with unrecognized ownership: %s", kind, name, output)
		return
	}
	args := []string{"image", "rm", fields[0]}
	if kind == "container" {
		args = []string{"container", "rm", "--force", fields[0]}
	}
	//nolint:gosec // G204: test harness removes only verified owned docker resource ID
	cmd := exec.CommandContext(ctx, s.docker, args...)
	cmd.WaitDelay = 2 * time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("remove owned %s: %v\n%s", kind, err, output)
	}
}

func (s *firstRunSandbox) start(t *testing.T) {
	t.Helper()
	s.command(t, nil, "start", s.container)
}

// Docker keeps both streams even when the binary exits before logs is called.
func (s *firstRunSandbox) output(t *testing.T) (stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	//nolint:gosec // G204: test harness reads logs of owned container
	cmd := exec.CommandContext(ctx, s.docker, "logs", s.container)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker logs: %v\nstdout:\n%s\nstderr:\n%s", err, outBuf.String(), errBuf.String())
	}
	return outBuf.String(), errBuf.String()
}

func (s *firstRunSandbox) wait(t *testing.T, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	//nolint:gosec // G204: test harness waits on owned container
	cmd := exec.CommandContext(ctx, s.docker, "wait", s.container)
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "0" {
		stdout, stderr := s.output(t)
		t.Fatalf("binary did not exit successfully within %s: %v (%s)\nstdout:\n%s\nstderr:\n%s", timeout, err, output, stdout, stderr)
	}
	state := strings.TrimSpace(string(s.command(t, nil, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}} {{.State.Error}}", s.container)))
	if state != "exited 0 false" {
		t.Fatalf("binary did not exit cleanly: %s", state)
	}
}
