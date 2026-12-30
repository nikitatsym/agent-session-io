//go:build darwin || linux

package runtimeprobe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxLsofFilesPerQuery = 128
	lsofPipeDelay        = time.Second
)

var errLsofTimeout = fmt.Errorf(
	"inspection incomplete: the %s deadline for lsof expired",
	lsofLimit,
)

var errLsofCutOff = errors.New("lsof output was cut off")

// lsof matches named files by device and inode even if it can't stat a mount point.
var lsofMountWarning = regexp.MustCompile(
	`(?m)^\S+: WARNING: can't stat\(\) .+ file system .+\n` +
		` +Output information may be incomplete\.\n` +
		`(?: +assuming "dev=[0-9a-f]+" from mount table\n)?`,
)

type unixInspector struct {
	uid      uint64
	psPath   string
	lsofPath string
	lsofErr  error
	// macOS has no /proc/<pid>/exe link.
	readExecutable func(pid uint64) (string, error)
}

func NewInspector() (Inspector, error) {
	psPath, err := exec.LookPath("ps")
	if err != nil {
		return nil, fmt.Errorf(
			"%w: ps executable is unavailable: %w",
			ErrUnsupported,
			err,
		)
	}
	lsofPath, lsofErr := exec.LookPath("lsof")
	return &unixInspector{
		uid:      uint64(os.Getuid()),
		psPath:   psPath,
		lsofPath: lsofPath,
		lsofErr:  lsofErr,

		readExecutable: platformReadExecutable,
	}, nil
}

func (inspector *unixInspector) Processes(ctx context.Context) ([]Process, error) {
	output, err := inspector.ps(ctx, "-axo", "uid=,pid=,lstart=,comm=")
	if err != nil {
		return nil, fmt.Errorf("enumerate processes: %w", err)
	}
	processes, err := parsePSProcesses(output, inspector.uid)
	if err != nil {
		return nil, fmt.Errorf("parse process roster: %w", err)
	}
	refined, err := inspector.refineProcesses(processes)
	if err != nil {
		return nil, err
	}
	return normalizeProcesses(refined), nil
}

func (inspector *unixInspector) refineProcesses(processes []Process) ([]Process, error) {
	refined := make([]Process, 0, len(processes))
	for _, candidate := range processes {
		process, err := platformRefineProcess(candidate)
		if errors.Is(err, ErrProcessNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf(
				"read identity of process %d (%s): %w",
				candidate.Identity.PID,
				candidate.Executable,
				err,
			)
		}
		refined = append(refined, inspector.withLinkedExecutable(process))
	}
	return refined, nil
}

func (inspector *unixInspector) Process(ctx context.Context, pid uint64) (Process, error) {
	process, err := inspector.sampleProcess(ctx, pid)
	if err != nil || process.ExecutablePath != "" {
		return process, err
	}
	if inspector.readExecutable == nil {
		process = process.withExecutable(inspector.lsofExecutablePath(ctx, pid))
	}
	if process.ExecutablePath != "" {
		return process, nil
	}
	// The process may have exited during the path lookup.
	after, err := inspector.sampleProcess(ctx, pid)
	if err != nil {
		return Process{}, errors.Join(err, process.ExecutablePathErr)
	}
	if after.Identity != process.Identity {
		return Process{}, ErrProcessNotFound
	}
	return process, nil
}

func (inspector *unixInspector) stillRunning(ctx context.Context, owner Process) (bool, error) {
	current, err := inspector.Process(ctx, owner.Identity.PID)
	if errors.Is(err, ErrProcessNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf(
			"recheck owner process %d (%s): %w",
			owner.Identity.PID,
			owner.Executable,
			err,
		)
	}
	return current.Identity == owner.Identity, nil
}

func (inspector *unixInspector) sampleProcess(ctx context.Context, pid uint64) (Process, error) {
	if pid == 0 {
		return Process{}, ErrProcessNotFound
	}
	output, err := inspector.ps(
		ctx,
		"-p",
		strconv.FormatUint(pid, 10),
		"-o",
		"uid=,pid=,lstart=,comm=",
	)
	if exitedForNoMatch(err) {
		return Process{}, fmt.Errorf("%w: %w", ErrProcessNotFound, err)
	}
	if err != nil {
		return Process{}, fmt.Errorf("run ps: %w", err)
	}
	processes, err := parsePSProcesses(output, inspector.uid)
	if err != nil {
		return Process{}, fmt.Errorf("parse ps output: %w", err)
	}
	if len(processes) == 0 {
		return Process{}, ErrProcessNotFound
	}
	process, err := platformRefineProcess(processes[0])
	if err != nil {
		return Process{}, fmt.Errorf("read process identity: %w", err)
	}
	return inspector.withLinkedExecutable(process), nil
}

func (inspector *unixInspector) withLinkedExecutable(process Process) Process {
	if inspector.readExecutable == nil {
		return process
	}
	return process.withExecutable(inspector.readExecutable(process.Identity.PID))
}

func (process Process) withExecutable(path string, err error) Process {
	if path != "" {
		process.Executable, process.ExecutablePath = filepath.Base(path), path
	}
	process.ExecutablePathErr = err
	return process
}

func (inspector *unixInspector) ps(ctx context.Context, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, inspector.psPath, args...)
	command.Env = stableProcessEnvironment()
	output, err := command.Output()
	return output, withStderr(err)
}

func exitedForNoMatch(err error) bool {
	var exitError *exec.ExitError
	return errors.As(err, &exitError) && exitError.ExitCode() == 1 &&
		len(exitError.Stderr) == 0 && !errors.Is(err, errLsofCutOff)
}

func withStderr(err error) error {
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || len(exitError.Stderr) == 0 {
		return err
	}
	return fmt.Errorf("%w: %s", err, bytes.TrimSpace(exitError.Stderr))
}

func stableProcessEnvironment() []string {
	environment := os.Environ()
	result := make([]string, 0, len(environment)+3)
	for _, value := range environment {
		if strings.HasPrefix(value, "LC_ALL=") ||
			strings.HasPrefix(value, "LANG=") ||
			strings.HasPrefix(value, "TZ=") {
			continue
		}
		result = append(result, value)
	}
	return append(result, "LC_ALL=C", "LANG=C", "TZ=UTC")
}

func parsePSProcesses(data []byte, uid uint64) ([]Process, error) {
	var processes []Process
	for lineNumber, line := range bytes.Split(data, []byte{'\n'}) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 8 {
			return nil, fmt.Errorf("line %d has %d fields, want at least 8", lineNumber+1, len(fields))
		}
		processUID, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d UID: %w", lineNumber+1, err)
		}
		if processUID < 0 || uint64(processUID) != uid {
			continue
		}
		pid, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d PID: %w", lineNumber+1, err)
		}
		startedAt, err := time.ParseInLocation(
			"Mon Jan 2 15:04:05 2006",
			strings.Join(fields[2:7], " "),
			time.UTC,
		)
		if err != nil {
			return nil, fmt.Errorf("line %d start time: %w", lineNumber+1, err)
		}
		executable := strings.Join(fields[7:], " ")
		processes = append(processes, Process{
			Identity:   ProcessIdentity{PID: pid, StartedAt: startedAt},
			Executable: filepath.Base(executable),
			ExecutablePath: func() string {
				if filepath.IsAbs(executable) {
					return executable
				}
				return ""
			}(),
		})
	}
	return processes, nil
}

func (inspector *unixInspector) FileUses(
	ctx context.Context,
	paths []string,
) ([]FileUse, error) {
	if len(paths) == 0 {
		return []FileUse{}, nil
	}
	if inspector.lsofErr != nil {
		return nil, fmt.Errorf(
			"%w: lsof executable is unavailable: %w",
			ErrFileUseUnavailable,
			inspector.lsofErr,
		)
	}
	before, err := inspector.Processes(ctx)
	if err != nil {
		return nil, fmt.Errorf("sample processes before file inspection: %w", err)
	}
	beforeByPID := processesByPID(before)
	literalByClean := make(map[string][]string, len(paths))
	cleanPaths := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			return nil, errors.New("candidate file path is empty")
		}
		clean := canonicalUnixPath(path)
		if _, exists := literalByClean[clean]; !exists {
			cleanPaths = append(cleanPaths, clean)
		}
		literalByClean[clean] = append(literalByClean[clean], path)
	}
	slices.Sort(cleanPaths)

	var uses []FileUse
	for start := 0; start < len(cleanPaths); start += maxLsofFilesPerQuery {
		end := min(start+maxLsofFilesPerQuery, len(cleanPaths))
		observed, err := inspector.lsofFileOwners(ctx, cleanPaths[start:end])
		if err != nil {
			return nil, err
		}
		for path, pids := range observed {
			for _, pid := range pids {
				owner, found := beforeByPID[pid]
				if !found {
					continue
				}
				running, err := inspector.stillRunning(ctx, owner)
				if err != nil {
					return nil, err
				}
				if !running {
					continue
				}
				for _, literal := range literalByClean[path] {
					uses = append(uses, FileUse{
						Path:    literal,
						Process: owner.Identity,
					})
				}
			}
		}
	}
	return normalizeFileUses(uses), nil
}

func (inspector *unixInspector) lsofFileOwners(
	ctx context.Context,
	paths []string,
) (map[string][]uint64, error) {
	arguments := []string{"-nP", "-Fpn", "--"}
	arguments = append(arguments, paths...)
	output, err := inspector.lsofMatches(ctx, arguments...)
	if err != nil {
		return nil, fmt.Errorf("inspect exact file uses: %w", err)
	}
	owners := make(map[string][]uint64)
	var pid uint64
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			value, parseErr := strconv.ParseUint(string(line[1:]), 10, 64)
			if parseErr != nil {
				return nil, fmt.Errorf("parse lsof process field %q: %w", line, parseErr)
			}
			pid = value
		case 'n':
			if pid == 0 {
				return nil, fmt.Errorf("lsof file field %q has no process", line)
			}
			path := canonicalUnixPath(string(line[1:]))
			if _, candidate := owners[path]; candidate {
				owners[path] = append(owners[path], pid)
				continue
			}
			for _, requested := range paths {
				if path == requested {
					owners[path] = append(owners[path], pid)
					break
				}
			}
		}
	}
	for path := range owners {
		slices.Sort(owners[path])
		owners[path] = slices.Compact(owners[path])
	}
	return owners, nil
}

func canonicalUnixPath(path string) string {
	clean := filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(clean)
	if err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

func (inspector *unixInspector) LoopbackListeners(
	ctx context.Context,
) ([]LoopbackListener, error) {
	if inspector.lsofErr != nil {
		return nil, fmt.Errorf(
			"%w: lsof executable is unavailable: %w",
			ErrUnsupported,
			inspector.lsofErr,
		)
	}
	before, err := inspector.Processes(ctx)
	if err != nil {
		return nil, fmt.Errorf("sample processes before listener inspection: %w", err)
	}
	beforeByPID := processesByPID(before)
	output, err := inspector.lsofMatches(
		ctx,
		"-nP",
		"-a",
		"-iTCP",
		"-sTCP:LISTEN",
		"-Fpn",
	)
	if err != nil {
		return nil, fmt.Errorf("inspect loopback listeners: %w", err)
	}
	observed, err := parseLsofListeners(output)
	if err != nil {
		return nil, err
	}
	var listeners []LoopbackListener
	for _, listener := range observed {
		owner, found := beforeByPID[listener.pid]
		if !found {
			continue
		}
		running, err := inspector.stillRunning(ctx, owner)
		if err != nil {
			return nil, err
		}
		if !running {
			continue
		}
		listeners = append(listeners, LoopbackListener{
			Network: listener.network,
			Address: listener.address,
			Process: owner.Identity,
		})
	}
	return normalizeListeners(listeners), nil
}

func (inspector *unixInspector) lsofExecutablePath(
	ctx context.Context,
	pid uint64,
) (string, error) {
	output, err := inspector.runLsof(
		ctx,
		"-a",
		"-p",
		strconv.FormatUint(pid, 10),
		"-d",
		"txt",
		"-Fn",
	)
	if err != nil {
		// For a single executable, exit 1 leaves no confirmed path.
		return "", fmt.Errorf("find its executable with lsof: %w", err)
	}
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if len(line) > 1 && line[0] == 'n' && filepath.IsAbs(string(line[1:])) {
			return string(line[1:]), nil
		}
	}
	return "", errors.New("lsof returned no executable path")
}

// One unopened file can cause exit 1 without invalidating other matches.
func (inspector *unixInspector) lsofMatches(
	ctx context.Context,
	arguments ...string,
) ([]byte, error) {
	output, err := inspector.runLsof(ctx, arguments...)
	if exitedForNoMatch(err) {
		return output, nil
	}
	return output, err
}

type lsofStream struct {
	bytes.Buffer
	readErr error
}

func (stream *lsofStream) ReadFrom(reader io.Reader) (int64, error) {
	count, err := stream.Buffer.ReadFrom(reader)
	if errors.Is(err, os.ErrClosed) {
		// Only an expired WaitDelay makes Run close a pipe mid-read.
		err = exec.ErrWaitDelay
	}
	stream.readErr = err
	return count, err
}

func (inspector *unixInspector) runLsof(
	ctx context.Context,
	arguments ...string,
) ([]byte, error) {
	if inspector.lsofErr != nil {
		return nil, fmt.Errorf("lsof executable is unavailable: %w", inspector.lsofErr)
	}
	deadline, shared := ctx.Value(lsofDeadlineKey{}).(time.Time)
	if !shared {
		deadline = time.Now().Add(lsofLimit)
	}
	ctx, cancel := context.WithDeadlineCause(ctx, deadline, errLsofTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, inspector.lsofPath, arguments...)
	// A child of lsof can hold the output pipes open after lsof is killed.
	command.WaitDelay = lsofPipeDelay
	// Cmd.Output can omit the middle of stderr, including errors.
	var stdout, stderr lsofStream
	command.Stdout, command.Stderr = &stdout, &stderr
	finished := make(chan error, 1)
	go func() { finished <- command.Run() }()
	select {
	case err := <-finished:
		if err != nil && ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			exitError.Stderr = lsofMountWarning.ReplaceAll(stderr.Bytes(), nil)
			readErr := stdout.readErr
			if !errors.Is(readErr, stderr.readErr) {
				readErr = errors.Join(readErr, stderr.readErr)
			}
			if readErr != nil {
				// Run hides read errors behind a non-zero exit status.
				err = fmt.Errorf("%w: %w: %w", errLsofCutOff, readErr, err)
			}
		}
		return stdout.Bytes(), withStderr(err)
	case <-ctx.Done():
		// Run can still block if the kernel cannot kill lsof immediately.
		return nil, context.Cause(ctx)
	}
}

func processesByPID(processes []Process) map[uint64]Process {
	result := make(map[uint64]Process, len(processes))
	for _, process := range processes {
		result[process.Identity.PID] = process
	}
	return result
}

type unixListenerOwner struct {
	pid     uint64
	network string
	address netip.AddrPort
}

func parseLsofListeners(data []byte) ([]unixListenerOwner, error) {
	var result []unixListenerOwner
	var pid uint64
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			value, err := strconv.ParseUint(string(line[1:]), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parse lsof process field %q: %w", line, err)
			}
			pid = value
		case 'n':
			if pid == 0 {
				return nil, fmt.Errorf("lsof listener field %q has no process", line)
			}
			name := strings.TrimSpace(string(line[1:]))
			if space := strings.IndexByte(name, ' '); space >= 0 {
				name = name[:space]
			}
			address, err := netip.ParseAddrPort(name)
			if err != nil || !address.Addr().IsLoopback() {
				continue
			}
			network := "tcp6"
			if address.Addr().Is4() {
				network = "tcp4"
			}
			result = append(result, unixListenerOwner{
				pid:     pid,
				network: network,
				address: address,
			})
		}
	}
	return result, nil
}
