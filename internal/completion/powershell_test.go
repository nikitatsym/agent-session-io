//go:build windows || pwsh

package completion

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const powerShellProbe = `
$ErrorActionPreference = 'Stop'
. $env:SESSIONIO_TEST_SCRIPT
$line = $env:SESSIONIO_TEST_LINE
$result = TabExpansion2 $line $line.Length
foreach ($match in $result.CompletionMatches) {
    $line.Remove($result.ReplacementIndex, $result.ReplacementLength).Insert(
        $result.ReplacementIndex, $match.CompletionText)
}
`

func TestPowerShellPreservesUnmatchedArguments(t *testing.T) {
	directory := t.TempDir()
	var script bytes.Buffer
	if err := WritePowerShell(&script, testRoot(), true); err != nil {
		t.Fatal(err)
	}
	shell, stub, stubName := "pwsh", "#!/bin/sh\ncat \"$SESSIONIO_TEST_ANSWER\"\n", "sessionio"
	if runtime.GOOS == "windows" {
		shell, stub, stubName = "powershell", "@type \"%SESSIONIO_TEST_ANSWER%\"\r\n", "sessionio.cmd"
	}
	for name, content := range map[string]string{
		"script.ps1": script.String(),
		stubName:     stub,
		"none":       ":4\n",
		"one":        "abc\tdescription\n:4\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ answer, line, want string }{
		{"none", "sessionio show ", "sessionio show"},
		{"none", "sessionio show zzz", "sessionio show zzz"},
		{"none", "sessionio show 'a b'", "sessionio show 'a b'"},
		{"none", "sessionio show a,b", "sessionio show a,b"},
		{"one", "sessionio show a", "sessionio show abc"},
	} {
		t.Run(test.answer+" "+test.line, func(t *testing.T) {
			command := exec.Command(
				shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
				"-Command", powerShellProbe,
			)
			// An empty directory would hide fallback to file completion.
			command.Dir = directory
			command.Env = append(
				os.Environ(),
				"HOME="+directory,
				"PATH="+directory+string(os.PathListSeparator)+os.Getenv("PATH"),
				"POWERSHELL_TELEMETRY_OPTOUT=1",
				"SESSIONIO_TEST_SCRIPT="+filepath.Join(directory, "script.ps1"),
				"SESSIONIO_TEST_ANSWER="+filepath.Join(directory, test.answer),
				"SESSIONIO_TEST_LINE="+test.line,
			)
			output, err := command.CombinedOutput()
			if got := strings.TrimSpace(string(output)); err != nil || got != test.want {
				t.Fatalf("line = %s, error = %v, want %s", got, err, test.want)
			}
		})
	}
}
