package build

import (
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
    local url out
    while (($#)); do
        case "$1" in
            -o) out=$2; shift ;;
            -*) ;;
            *) url=$1 ;;
        esac
        shift
    done
    echo "$url" >> requests
    case "$url" in
        */checksums.txt) sha256sum auto_backup-agent-linux-arm64 > "$out" ;;
        *) cp auto_backup-agent-linux-arm64 "$out"
           if [[ $CASE == corrupt ]]; then echo bad >> "$out"; fi ;;
    esac
}
`
	const base = "https://proxy.test/https://github.com/J2026-dev/auto_backup/releases/latest/download/"
	const downloads = base + "checksums.txt\n" + base + "auto_backup-agent-linux-arm64\n"
	for _, tc := range []struct {
		name, requests string
		args           []string
		wantError      string
	}{
		{"release", downloads, nil, ""},
		{"corrupt", downloads, nil, "FAILED"},
		{"custom", "file:///opt/agent\n", []string{"--agent-url", "file:///opt/agent"}, ""},
		{"existing", "", nil, "Existing"},
		{"legacy", "", nil, "Existing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"requests": "", "auto_backup-agent-linux-arm64": "#!/bin/sh\n[ \"$1\" = --help ] && touch validated\n",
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
