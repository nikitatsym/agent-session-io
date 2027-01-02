package buildinfo

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/nikitatsym/agent-session-io/internal/fileid"
)

var (
	version        = "dev"
	commit         = ""
	date           = ""
	dirty          = "false"
	packageManager = ""
)

// Info describes the binary build.
type Info struct {
	Version        string `json:"version"`
	Commit         string `json:"commit,omitempty"`
	Date           string `json:"date,omitempty"`
	Dirty          bool   `json:"dirty"`
	PackageManager string `json:"package_manager,omitempty"`
}

// Identity uses the version and commit, plus the executable's path and file stamp
// when the commit is unknown or the build includes uncommitted changes.
func (info Info) Identity() (string, error) {
	identity := info.Version + " " + info.Commit
	if info.Commit != "" && !info.Dirty {
		return identity, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate sessionio executable: %w", err)
	}
	stamp, err := fileid.Stamp(path)
	if err != nil {
		return "", fmt.Errorf("identify sessionio executable: %w", err)
	}
	return identity + " " + path + " " + stamp, nil
}

// Current returns linker-provided build data with Go build metadata as a
// fallback for binaries installed with go install.
func Current() Info {
	result := Info{
		Version:        version,
		Commit:         commit,
		Date:           date,
		Dirty:          dirty == "true",
		PackageManager: packageManager,
	}

	goInfo, ok := debug.ReadBuildInfo()
	if !ok {
		return result
	}
	if result.Version == "dev" && goInfo.Main.Version != "" && goInfo.Main.Version != "(devel)" {
		result.Version = goInfo.Main.Version
	}
	for _, setting := range goInfo.Settings {
		switch setting.Key {
		case "vcs.revision":
			if result.Commit == "" {
				result.Commit = setting.Value
			}
		case "vcs.time":
			if result.Date == "" {
				result.Date = setting.Value
			}
		case "vcs.modified":
			result.Dirty = result.Dirty || setting.Value == "true"
		}
	}
	return result
}
