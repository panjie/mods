package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/panjie/mods/internal/pathutil"
	"github.com/panjie/mods/internal/platform"
	"github.com/panjie/mods/internal/proto"
)

const (
	// DefaultShellTimeout is the canonical default timeout for the native
	// shell and process tools when BuiltinToolsConfig.ShellTimeout is unset.
	// The config layer references this constant so there is a single source
	// of truth. It is a default, not a ceiling: per-call timeout_ms values
	// may be larger or smaller.
	DefaultShellTimeout = 60 * time.Second

	defaultShellProgressInterval = 2 * time.Second
)

// ShellProgress describes a still-running shell command for UI status updates.
type ShellProgress struct {
	Tool       string
	Purpose    string
	Command    string
	Elapsed    time.Duration
	LastOutput string
}

// ShellProgressHandler receives best-effort progress updates while a shell
// command is still running. It must not affect command output or completion.
type ShellProgressHandler func(context.Context, ShellProgress)

// ShellConfig configures the native shell tool.
type ShellConfig struct {
	Elevated   bool
	Root       string
	Timeout    time.Duration
	SudoPrompt SecretPromptHandler
	GitAuth    GitAuthHandler
	Progress   ShellProgressHandler
}

// resolveCallTimeout applies an optional per-call timeout_ms override to the
// configured default. A nil value leaves the default in place; a non-positive
// value is rejected. The override may be larger or smaller than the default.
func resolveCallTimeout(defaultTimeout time.Duration, timeoutMS *int64) (time.Duration, error) {
	if timeoutMS == nil {
		return defaultTimeout, nil
	}
	if *timeoutMS <= 0 {
		return 0, fmt.Errorf("timeout_ms must be positive")
	}
	return time.Duration(*timeoutMS) * time.Millisecond, nil
}

// RegisterShell registers the native shell tool.
func RegisterShell(registry *Registry, cfg ShellConfig) error {
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultShellTimeout
	}
	desc := PosixShellRunDescription
	if runtime.GOOS == "windows" {
		desc = WindowsShellRunDescription
	}
	return registry.Register(Tool{
		Kind:          ToolKindShell,
		TimeoutPolicy: TimeoutPolicySelf,
		Capabilities:  ToolCapabilities{Mutable: true, ShellExecution: true},
		Validate:      validateCommandArguments,
		Spec: proto.ToolSpec{
			Name:        "shell_run",
			Description: elevationDescription(desc),
			InputSchema: commandSchema(map[string]any{
				"cwd":        stringProp("Optional literal working directory; defaults to the cwd. Use instead of cd or Set-Location."),
				"command":    stringProp("Shell command to run."),
				"secret_env": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Environment variable names mapped to secret references returned by request_user_input."},
				"timeout_ms": integerProp("Optional positive timeout in milliseconds; overrides the configured default (builtin-tools.shell-timeout) and may be larger or smaller than it."),
			}, "command"),
		},
		Call: func(ctx context.Context, data json.RawMessage) (string, error) {
			var args struct {
				Elevated  bool              `json:"elevated"`
				Purpose   string            `json:"purpose"`
				Command   string            `json:"command"`
				Cwd       string            `json:"cwd"`
				SecretEnv map[string]string `json:"secret_env"`
				TimeoutMS *int64            `json:"timeout_ms"`
			}
			if err := decodeArgs(data, &args); err != nil {
				return "", err
			}
			if err := validateSecretEnv(args.SecretEnv); err != nil {
				return "", err
			}
			cwd, cwdErr := NormalizeExecutionCwd(root, args.Cwd)
			if cwdErr != nil {
				return "", cwdErr
			}
			callCfg := cfg
			callCfg.Elevated = args.Elevated
			callCfg.Timeout, err = resolveCallTimeout(cfg.Timeout, args.TimeoutMS)
			if err != nil {
				return "", err
			}
			return runShellCommand(ctx, callCfg, cwd, "shell_run", args.Purpose, args.Command, args.SecretEnv, cfg.SudoPrompt, shellCommand)
		},
	})
}

// RegisterPowerShell registers the native PowerShell tool.
func RegisterPowerShell(registry *Registry, cfg ShellConfig) error {
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultShellTimeout
	}
	return registry.Register(Tool{
		Kind:          ToolKindShell,
		TimeoutPolicy: TimeoutPolicySelf,
		Capabilities:  ToolCapabilities{Mutable: true, ShellExecution: true},
		Validate:      validateCommandArguments,
		Spec: proto.ToolSpec{
			Name:        "powershell_run",
			Description: elevationDescription(PowerShellRunDescription),
			InputSchema: commandSchema(map[string]any{
				"cwd":        stringProp("Optional literal working directory; defaults to the cwd. Use instead of cd or Set-Location."),
				"command":    stringProp("PowerShell command to run directly."),
				"secret_env": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Environment variable names mapped to secret references returned by request_user_input."},
				"timeout_ms": integerProp("Optional positive timeout in milliseconds; overrides the configured default (builtin-tools.shell-timeout) and may be larger or smaller than it."),
			}, "command"),
		},
		Call: func(ctx context.Context, data json.RawMessage) (string, error) {
			var args struct {
				Elevated  bool              `json:"elevated"`
				Purpose   string            `json:"purpose"`
				Command   string            `json:"command"`
				Cwd       string            `json:"cwd"`
				SecretEnv map[string]string `json:"secret_env"`
				TimeoutMS *int64            `json:"timeout_ms"`
			}
			if err := decodeArgs(data, &args); err != nil {
				return "", err
			}
			if err := validateSecretEnv(args.SecretEnv); err != nil {
				return "", err
			}
			cwd, cwdErr := NormalizeExecutionCwd(root, args.Cwd)
			if cwdErr != nil {
				return "", cwdErr
			}
			callCfg := cfg
			callCfg.Elevated = args.Elevated
			callCfg.Timeout, err = resolveCallTimeout(cfg.Timeout, args.TimeoutMS)
			if err != nil {
				return "", err
			}
			return runShellCommand(ctx, callCfg, cwd, "powershell_run", args.Purpose, args.Command, args.SecretEnv, nil, powerShellCommand)
		},
	})
}

type ShellExitError struct {
	Code int
}

func (e ShellExitError) Error() string {
	return fmt.Sprintf("command exited with status %d", e.Code)
}

// ExitCode returns the process exit status carried by the error.
func (e ShellExitError) ExitCode() int {
	return e.Code
}

type ShellRunner struct {
	Elevated         bool
	Root             string
	Tool             string
	Purpose          string
	Timeout          time.Duration
	BuildCommand     func(context.Context, string) *exec.Cmd
	Env              map[string]string
	GitAuth          GitAuthHandler
	Progress         ShellProgressHandler
	ProgressInterval time.Duration
}

func (r ShellRunner) Run(ctx context.Context, command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("command is required")
	}
	if r.Timeout <= 0 {
		r.Timeout = DefaultShellTimeout
	}
	if r.BuildCommand == nil {
		return "", fmt.Errorf("shell runner command builder is required")
	}
	out := newShellOutput()
	result, err := (commandRunner{
		Elevated: r.Elevated,
		Parent:   ctx,
		Timeout:  r.Timeout,
		BuildCommand: func(runCtx context.Context) *exec.Cmd {
			cmd := r.BuildCommand(runCtx, command)
			cmd.Dir = r.Root
			if len(r.Env) > 0 {
				cmd.Env = commandEnv(cmd.Environ(), r.Env)
			}
			return cmd
		},
		Prepare: func(runCtx context.Context, cmd *exec.Cmd) (func(), error) {
			return prepareGitAuth(runCtx, cmd, command, r.GitAuth)
		},
		Stdout: out,
		Stderr: out,
		Progress: func(elapsed time.Duration) {
			r.reportProgress(ctx, command, elapsed, out)
		},
		Interval: r.ProgressInterval,
	}).Run()
	text := out.String()
	if err != nil {
		return text, err
	}
	if result.TimedOut {
		return text, fmt.Errorf("command timed out after %s", r.Timeout)
	}
	if result.ExitCode != nil && *result.ExitCode != 0 {
		return appendExitStatus(text, *result.ExitCode), ShellExitError{Code: *result.ExitCode}
	}
	if result.WaitError != nil {
		var exitErr *exec.ExitError
		if errors.As(result.WaitError, &exitErr) {
			text = appendExitStatus(text, exitErr.ExitCode())
			return text, ShellExitError{Code: exitErr.ExitCode()}
		}
		return text, result.WaitError
	}
	return text, nil
}

func (r ShellRunner) reportProgress(ctx context.Context, command string, elapsed time.Duration, out *shellOutput) {
	if r.Progress == nil {
		return
	}
	r.Progress(ctx, ShellProgress{
		Tool:       r.Tool,
		Purpose:    r.Purpose,
		Command:    command,
		Elapsed:    elapsed,
		LastOutput: out.LastLine(),
	})
}

func runShellCommand(ctx context.Context, cfg ShellConfig, root, toolName, purpose, command string, env map[string]string, sudoPrompt SecretPromptHandler, buildCmd func(context.Context, string) *exec.Cmd) (string, error) {
	prepared, cleanup, err := prepareSudoCommand(ctx, command, sudoPrompt)
	if err != nil {
		return "", err
	}
	defer cleanup()
	for key, value := range prepared.Env {
		if env == nil {
			env = map[string]string{}
		}
		env[key] = value
	}
	return ShellRunner{
		Elevated:     cfg.Elevated,
		Root:         root,
		Tool:         toolName,
		Purpose:      purpose,
		Timeout:      cfg.Timeout,
		BuildCommand: buildCmd,
		Env:          env,
		GitAuth:      cfg.GitAuth,
		Progress:     cfg.Progress,
	}.Run(ctx, prepared.Command)
}

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateSecretEnv(env map[string]string) error {
	for name := range env {
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("invalid environment variable name %q", name)
		}
		if pathutil.IsStableEnvName(name) {
			return fmt.Errorf("environment variable name %q is reserved for path classification", name)
		}
	}
	return nil
}

type shellOutput struct{ *boundedOutput }

func newShellOutput() *shellOutput {
	return &shellOutput{boundedOutput: newBoundedOutput(commandOutputLimit)}
}

func (w *shellOutput) String() string { return w.Snapshot().Text }

func appendExitStatus(text string, code int) string {
	if text != "" {
		return text + fmt.Sprintf("\n[exit status %d]", code)
	}
	return fmt.Sprintf("[exit status %d]", code)
}

// ShellReviewInvocation returns the invocation built by the execution path,
// without starting a process. It is display metadata, never authorization.
func ShellReviewInvocation(tool, command string) (string, []string) {
	var cmd *exec.Cmd
	if tool == "powershell_run" {
		cmd = powerShellCommand(context.Background(), command)
	} else {
		cmd = shellCommand(context.Background(), command)
	}
	return cmd.Path, append([]string(nil), cmd.Args...)
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return powerShellCommand(ctx, command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

// powerShellOutputEncodingPrefix forces the child PowerShell host to encode
// its redirected stdout/stderr as UTF-8. Without it the host encodes output
// with the console codepage (GBK on zh-CN, CP437 on en-US), which
// decodeCommandOutput can only recover lossily, corrupting non-ASCII text.
const powerShellOutputEncodingPrefix = `[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false); `

func powerShellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, windowsPowerShellExe(), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", powerShellOutputEncodingPrefix+command)
	platform.HideCommandWindow(cmd)
	return cmd
}

var (
	winPwshExe     string
	winPwshExeOnce sync.Once
)

// windowsPowerShellExe resolves the PowerShell host that executes shell_run /
// powershell_run commands. PowerShell 7 (pwsh.exe) is preferred when on PATH:
// it ships Get-FileHash as a core cmdlet (scoop and other package managers
// rely on it for hash verification, and the PS5.1 -NoProfile auto-load timing
// is unreliable on some locales). When pwsh.exe is absent it falls back to
// Windows PowerShell 5.1 (powershell.exe).
func windowsPowerShellExe() string {
	winPwshExeOnce.Do(func() {
		if p, err := exec.LookPath("pwsh.exe"); err == nil {
			winPwshExe = p
			return
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil {
			winPwshExe = p
		}
	})
	return winPwshExe
}
