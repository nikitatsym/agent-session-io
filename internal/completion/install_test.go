package completion

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestInstallZshPreservesProfileAndIsIdempotent(t *testing.T) {
	homeDir := t.TempDir()
	configDir := filepath.Join(homeDir, ".config")
	profilePath := filepath.Join(homeDir, ".zshrc")
	if err := os.WriteFile(profilePath, []byte("export KEEP_ME=1\n"), 0o600); err != nil {
		t.Fatalf("write profile fixture: %v", err)
	}

	environment := Environment{
		HomeDir:   homeDir,
		ConfigDir: configDir,
		Shell:     "/bin/zsh",
		RuntimeOS: "darwin",
	}
	root := testRoot()

	first, err := Install(root, environment, "", "")
	if err != nil {
		t.Fatalf("install completion: %v", err)
	}
	second, err := Install(root, environment, "zsh", "")
	if err != nil {
		t.Fatalf("reinstall completion: %v", err)
	}
	if first.ScriptPath != second.ScriptPath {
		t.Fatalf("script path changed from %q to %q", first.ScriptPath, second.ScriptPath)
	}

	script := readFile(t, first.ScriptPath)
	if !strings.Contains(script, "#compdef sessionio") {
		t.Fatalf("completion script does not target sessionio:\n%s", script)
	}
	profile := readFile(t, profilePath)
	if !strings.HasPrefix(profile, "export KEEP_ME=1\n") {
		t.Fatalf("existing profile content was not preserved:\n%s", profile)
	}
	if strings.Count(profile, blockStart) != 1 || strings.Count(profile, blockEnd) != 1 {
		t.Fatalf("managed block is not idempotent:\n%s", profile)
	}
	info, err := os.Stat(profilePath)
	if err != nil {
		t.Fatalf("stat profile: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("profile mode = %o, want 600", info.Mode().Perm())
	}
}

func TestInstallFishUsesAutoloadDirectoryWithoutProfile(t *testing.T) {
	homeDir := t.TempDir()
	configDir := filepath.Join(homeDir, "config")
	result, err := Install(
		testRoot(),
		Environment{
			HomeDir:   homeDir,
			ConfigDir: configDir,
			Shell:     "/usr/bin/fish",
			RuntimeOS: "linux",
		},
		"",
		"",
	)
	if err != nil {
		t.Fatalf("install completion: %v", err)
	}

	wantPath := filepath.Join(configDir, "fish", "completions", "sessionio.fish")
	if result.ScriptPath != wantPath {
		t.Fatalf("script path = %q, want %q", result.ScriptPath, wantPath)
	}
	if len(result.ProfilePaths) != 0 {
		t.Fatalf("profile paths = %v, want none", result.ProfilePaths)
	}
	if !strings.Contains(readFile(t, result.ScriptPath), "sessionio") {
		t.Fatal("fish completion script does not mention sessionio")
	}
}

func TestInstallPowerShellRequiresKnownProfile(t *testing.T) {
	homeDir := t.TempDir()
	_, err := Install(
		testRoot(),
		Environment{
			HomeDir:   homeDir,
			ConfigDir: filepath.Join(homeDir, "config"),
			RuntimeOS: "windows",
		},
		"powershell",
		"",
	)
	if err == nil || !strings.Contains(err.Error(), "PowerShell profile is unknown") {
		t.Fatalf("error = %v, want unknown profile error", err)
	}
}

func TestInstallPowerShellConnectsExplicitProfile(t *testing.T) {
	homeDir := t.TempDir()
	profilePath := filepath.Join(homeDir, "PowerShell", "profile.ps1")
	result, err := Install(
		testRoot(),
		Environment{
			HomeDir:   homeDir,
			ConfigDir: filepath.Join(homeDir, "config"),
			RuntimeOS: "windows",
		},
		"pwsh",
		profilePath,
	)
	if err != nil {
		t.Fatalf("install completion: %v", err)
	}
	if result.Shell != "powershell" {
		t.Fatalf("shell = %q, want powershell", result.Shell)
	}
	profile := readFile(t, profilePath)
	if !strings.Contains(profile, "Test-Path -LiteralPath") {
		t.Fatalf("PowerShell profile does not load completion:\n%s", profile)
	}
	if !strings.Contains(readFile(t, result.ScriptPath), "Register-ArgumentCompleter") {
		t.Fatal("PowerShell completion script does not register a completer")
	}
}

func TestInstallBashConnectsLoginAndInteractiveProfilesOnDarwin(t *testing.T) {
	homeDir := t.TempDir()
	result, err := Install(
		testRoot(),
		Environment{
			HomeDir:   homeDir,
			ConfigDir: filepath.Join(homeDir, "config"),
			RuntimeOS: "darwin",
		},
		"bash",
		"",
	)
	if err != nil {
		t.Fatalf("install completion: %v", err)
	}
	if len(result.ProfilePaths) != 2 {
		t.Fatalf("profile paths = %v, want bashrc and bash_profile", result.ProfilePaths)
	}
	for _, profilePath := range result.ProfilePaths {
		profile := readFile(t, profilePath)
		if !strings.Contains(profile, blockStart) {
			t.Fatalf("profile %s does not contain managed block", profilePath)
		}
	}
}

func TestInstallRejectsMalformedManagedBlock(t *testing.T) {
	homeDir := t.TempDir()
	profilePath := filepath.Join(homeDir, ".zshrc")
	if err := os.WriteFile(profilePath, []byte(blockStart+"\n"), 0o644); err != nil {
		t.Fatalf("write profile fixture: %v", err)
	}

	_, err := Install(
		testRoot(),
		Environment{
			HomeDir:   homeDir,
			ConfigDir: filepath.Join(homeDir, ".config"),
			Shell:     "zsh",
			RuntimeOS: "linux",
		},
		"",
		"",
	)
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("error = %v, want malformed marker error", err)
	}
}

const savedProfile = "export KEEP_ME=1\n"

func saveProfile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".bashrc")
	if err := os.WriteFile(path, []byte(savedProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func siblings(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if entry.Name() != filepath.Base(path) {
			paths = append(paths, filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}
	return paths
}

func TestRefusedReplacementPreservesProfile(t *testing.T) {
	path := saveProfile(t)
	refused := errors.New("replacement refused")
	files := diskProfileFiles()
	files.rename = func(source string, destination string) error {
		if destination == path {
			return refused
		}
		return os.Rename(source, destination)
	}

	if err := files.write(path, []byte("updated\n")); !errors.Is(err, refused) {
		t.Fatalf("error = %v, want the refusal", err)
	}
	if profile := readFile(t, path); profile != savedProfile {
		t.Fatalf("profile = %q", profile)
	}
	if left := siblings(t, path); len(left) != 0 {
		t.Fatalf("files left beside the profile: %v", left)
	}
}

type faultyProfile struct {
	*os.File
	faults map[string]error
}

func (profile faultyProfile) Chmod(mode os.FileMode) error {
	return errors.Join(profile.faults["chmod"], profile.File.Chmod(mode))
}

func (profile faultyProfile) Write(content []byte) (int, error) {
	count, err := profile.File.Write(content)
	return count, errors.Join(profile.faults["write"], err)
}

func (profile faultyProfile) Sync() error {
	return errors.Join(profile.faults["sync"], profile.File.Sync())
}

func (profile faultyProfile) Close() error {
	return errors.Join(profile.faults["close"], profile.File.Close())
}

func TestProfileWriteReportsAllErrorsAndLeftoverPath(t *testing.T) {
	for _, steps := range [][]string{
		{"chmod", "close"},
		{"write", "close"},
		{"sync", "close"},
		{"close"},
		{"rename"},
	} {
		for _, removable := range []bool{true, false} {
			name := strings.Join(steps, "+")
			if !removable {
				name += "+remove"
			}
			t.Run(name, func(t *testing.T) {
				path := saveProfile(t)
				faults := map[string]error{}
				for _, step := range steps {
					faults[step] = errors.New(step + " failed")
				}
				if !removable {
					faults["remove"] = errors.New("remove failed")
				}
				files := diskProfileFiles()
				files.create = func(directory string) (temporaryProfile, error) {
					file, err := os.CreateTemp(directory, "temporary-*")
					return faultyProfile{File: file, faults: faults}, err
				}
				if faults["rename"] != nil {
					files.rename = func(string, string) error { return faults["rename"] }
				}
				if !removable {
					files.remove = func(string) error { return faults["remove"] }
				}

				err := files.write(path, []byte("updated\n"))
				for _, fault := range faults {
					if !errors.Is(err, fault) {
						t.Errorf("error = %v, want %v", err, fault)
					}
				}
				if profile := readFile(t, path); profile != savedProfile {
					t.Errorf("profile = %q", profile)
				}
				left := siblings(t, path)
				if removable {
					if len(left) != 0 {
						t.Errorf("files left beside the profile: %v", left)
					}
					return
				}
				if len(left) != 1 || !strings.Contains(err.Error(), left[0]) {
					t.Errorf("error = %v does not name the files left: %v", err, left)
				}
			})
		}
	}
}

func TestProfileWriteKeepsFileAtReusedTempPath(t *testing.T) {
	path := saveProfile(t)
	files := diskProfileFiles()
	files.rename = func(source string, destination string) error {
		if err := os.Rename(source, destination); err != nil {
			return err
		}
		return os.WriteFile(source, []byte("foreign\n"), 0o600)
	}

	if err := files.write(path, []byte("updated\n")); err != nil {
		t.Fatal(err)
	}
	if profile := readFile(t, path); profile != "updated\n" {
		t.Fatalf("profile = %q", profile)
	}
	if left := siblings(t, path); len(left) != 1 || readFile(t, left[0]) != "foreign\n" {
		t.Fatalf("files beside the profile = %v, want the foreign one", left)
	}
}

func TestDetectShellRejectsUnsupportedShell(t *testing.T) {
	_, err := detectShell("", Environment{Shell: "/bin/tcsh"})
	if err == nil || !strings.Contains(err.Error(), "unsupported shell") {
		t.Fatalf("error = %v, want unsupported shell error", err)
	}
}

func testRoot() *cobra.Command {
	root := &cobra.Command{Use: "sessionio"}
	root.AddCommand(&cobra.Command{
		Use: "example",
		Run: func(*cobra.Command, []string) {},
	})
	return root
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}
