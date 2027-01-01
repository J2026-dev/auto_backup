package build

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Run the real argument parsing, URL selection, checksum and --help validation.
// Stop before installation; no network, root access or service manager is needed.
func TestInstallerDownload(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux installer")
	}
	data, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script, _, ok := strings.Cut(string(data), `install_file "$agent_tmp"`)
	if !ok {
		t.Fatal("missing installer boundary")
	}
	script = strings.Replace(script, `CONFIG_DIR="/etc/auto_backup"`, `CONFIG_DIR="$PWD"`, 1)
	script = strings.Replace(script, `LEGACY_CONFIG_DIR="/etc/vaultfleet"`, `LEGACY_CONFIG_DIR="$PWD/legacy"`, 1)
	const mocks = `
id() { echo 0; }
uname() { if [[ $1 == -m ]]; then echo aarch64; else echo Linux; fi; }
curl() {
    [[ "$1" == -q ]] || return 1
    local url out protocols= redirects= limit= globoff=
    while (($#)); do
        case "$1" in
            -o) out=$2; shift ;;
            --proto) protocols=$2; shift ;;
            --proto-redir) redirects=$2; shift ;;
            --max-redirs) limit=$2; shift ;;
            --globoff) globoff=1 ;;
            -*) ;;
            *) url=$1 ;;
        esac
        shift
    done
    [[ $redirects == '=https' && $limit == 5 && $globoff == 1 ]] || return 1
    if [[ $url == http://* ]]; then
        [[ $protocols == '=http,https' ]] || return 1
    else
        [[ $protocols == '=https' ]] || return 1
    fi
    echo "$url" >> requests
    case "$url" in
        */checksums.txt)
            [[ $CASE != unavailable ]] || return 1
            sha256sum auto_backup-agent-linux-arm64 > "$out"
            if [[ $CASE == duplicate ]]; then sha256sum auto_backup-agent-linux-arm64 >> "$out"; fi ;;
        *) cp auto_backup-agent-linux-arm64 "$out"
           if [[ $CASE == corrupt ]]; then echo bad >> "$out"; fi ;;
    esac
}
`
	const agent = "#!/bin/sh\n[ \"$1\" = --help ] && touch validated\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(agent)))
	const base = "https://github.com/J2026-dev/auto_backup/releases/latest/download/"
	const sums = base + "checksums.txt\n"
	const binary = "https://proxy.test/" + base + "auto_backup-agent-linux-arm64\n"
	const downloads = sums + binary
	const custom = "https://mirror.test/agent?version=1"
	for _, tc := range []struct {
		name, requests string
		args           []string
		wantError      string
	}{
		{"release", downloads, nil, ""},
		{"corrupt", downloads, nil, "FAILED"},
		{"unavailable", sums, nil, "Cannot fetch"},
		{"duplicate", sums, nil, "duplicate"},
		{"pinnedRelease", binary, []string{"--agent-sha256", digest}, ""},
		{"custom", custom + "\n", []string{"--agent-url", custom, "--agent-sha256", digest}, ""},
		{"customMismatch", custom + "\n", []string{"--agent-url", custom, "--agent-sha256", strings.Repeat("a", 64)}, "FAILED"},
		{"missingDigest", "", []string{"--agent-url", custom}, "--agent-sha256"},
		{"invalidDigest", "", []string{"--agent-url", custom, "--agent-sha256", strings.Repeat("g", 64)}, "--agent-sha256"},
		{"file", "", []string{"--agent-url", "file:///opt/agent", "--agent-sha256", digest}, "--agent-url"},
		{"http", "", []string{"--agent-url", "http://127.0.0.1.test/a", "--agent-sha256", digest}, "--agent-url"},
		{"userinfo", "", []string{"--agent-url", "https://user@host/a", "--agent-sha256", digest}, "--agent-url"},
		{"local", "http://127.0.0.1:8080/a\n", []string{"--server", "http://localhost:8080", "--agent-url", "http://127.0.0.1:8080/a", "--agent-sha256", digest}, ""},
		{"localProxy", sums + "http://[::1]:8080/gh/" + base + "auto_backup-agent-linux-arm64\n", []string{"--github-proxy", "http://[::1]:8080/gh/"}, ""},
		{"httpServer", "", []string{"--server", "http://master.test"}, "--server"},
		{"httpProxy", "", []string{"--github-proxy", "http://proxy.test"}, "--github-proxy"},
		{"proxyUser", "", []string{"--github-proxy", "https://user@proxy.test"}, "--github-proxy"},
		{"proxyQuery", "", []string{"--github-proxy", "https://proxy.test/a?next="}, "--github-proxy"},
		{"proxyPath", "", []string{"--github-proxy", "https://proxy.test/x/../y"}, "--github-proxy"},
		{"existing", "", nil, "Existing"},
		{"legacy", "", nil, "Existing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"requests": "", "auto_backup-agent-linux-arm64": agent,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "legacy" {
				if err := os.Mkdir(filepath.Join(dir, "legacy"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "legacy", "agent.yaml"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "existing" {
				if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"-c", mocks + script, "install.sh", "--server", "https://master.test", "--token", "ek_test", "--github-proxy", "https://proxy.test/"}
			cmd := exec.Command("bash", append(args, tc.args...)...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CASE="+tc.name, "LC_ALL=C")
			output, err := cmd.CombinedOutput()
			if (err != nil) != (tc.wantError != "") || !strings.Contains(string(output), tc.wantError) {
				t.Fatalf("unexpected result: %v\n%s", err, output)
			}
			requests, err := os.ReadFile(filepath.Join(dir, "requests"))
			if err != nil || string(requests) != tc.requests {
				t.Fatalf("unexpected downloads: %q, %v", requests, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "validated")); (err == nil) != (tc.wantError == "") {
				t.Fatalf("unexpected --help execution: %v", err)
			}
		})
	}
}

func TestInstallScriptMatchesAcceptanceContract(t *testing.T) {
	data, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)

	if strings.Contains(script, `-z "$MASTER_URL" || -z "$ENROLL_TOKEN" || -z "$AGENT_URL" || -z "$AGENT_SHA256"`) {
		t.Fatal("agent url and sha256 must be optional for acceptance installer flow")
	}
	for _, want := range []string{
		`GITHUB_REPO="J2026-dev/auto_backup"`,
		`GITHUB_PROXY=""`,
		`--github-proxy`,
		`--agent-url <agent-binary-url>`,
		`proxy_url "https://github.com/${GITHUB_REPO}/releases/latest/download/auto_backup-agent-linux-${ARCH}"`,
		`local prefix="${GITHUB_PROXY%/}"`,
		`if [[ "$url" == "$prefix"/* ]]; then`,
		`echo "${prefix}/${url}"`,
		`if ! command -v restic &>/dev/null; then`,
		`install_file "$restic_bin" "${INSTALL_DIR}/restic"`,
		`if ! command -v rclone &>/dev/null; then`,
		`CONFIG_DIR="/etc/auto_backup"`,
		`LEGACY_CONFIG_DIR="/etc/vaultfleet"`,
		"ensure_command bunzip2 bzip2",
		"ensure_command unzip unzip",
		"apt-get install -y --no-install-recommends",
		"apk add --no-cache",
		"command -v rc-update",
		"rc-service auto_backup-agent restart",
		"nohup \"$INSTALL_DIR/auto_backup-agent\" --config \"$CONFIG_DIR/agent.yaml\"",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("install.sh missing %q", want)
		}
	}
}

func TestDockerfileInstallsRcloneForMasterStorageChecks(t *testing.T) {
	data, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := string(data)

	for _, want := range []string{
		"rclone",
		"apt-get install -y --no-install-recommends ca-certificates tzdata rclone iproute2",
		"ENTRYPOINT [\"auto_backup-entrypoint\"]",
		"host.docker.internal",
		"host-gateway",
		`if [ "${1#-}" != "$1" ]; then set -- auto_backup-master "$@"; fi`,
	} {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile missing %q", want)
		}
	}
}

func TestDockerAndWebUseProductName(t *testing.T) {
	for file, markers := range map[string][]string{
		"../docker-compose.yml":           {"name: auto_backup\nservices:\n  auto_backup:", "container_name: auto_backup", "image: ghcr.io/j2026-dev/auto_backup:", "./data:/data"},
		"Dockerfile":                      {`org.opencontainers.image.title="auto_backup"`, `org.opencontainers.image.source="https://github.com/J2026-dev/auto_backup"`},
		"../web/index.html":               {"<title>auto_backup</title>"},
		"../web/src/components/brand.tsx": {"auto_backup"},
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		for _, marker := range markers {
			if !strings.Contains(text, marker) {
				t.Errorf("%s missing %q", file, marker)
			}
		}
		if strings.Contains(strings.ToLower(text), "vaultfleet") {
			t.Errorf("unexpected legacy product label in %s", file)
		}
	}
}

func TestAgentScriptsPreserveSharedToolsAndCredentials(t *testing.T) {
	for _, file := range []string{"install.sh", "uninstall.sh"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, bad := range []string{"restic-real", `cat > "${INSTALL_DIR}/restic"`, "pkill -f"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s should not contain %q", file, bad)
			}
		}
		if file == "uninstall.sh" {
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "rm ") {
					switch strings.TrimSpace(line) {
					case `rm -f -- "$agent"`, `rm -f -- "$pidfile"`, `rm -f -- "$unit"`, `rm -f -- "$openrc"`:
					default:
						t.Errorf("unexpected uninstall target: %s", line)
					}
				}
			}
		}
	}
}
