package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

// Env holds the process inputs and injectable seams for tests.
type Env struct {
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	StdoutTTY func() bool
	StderrTTY func() bool
	StdinTTY  func() bool
	Getenv    func(string) string
	HomeDir   func() (string, error)
	Sleep     func(context.Context, time.Duration) error
	Now       func() time.Time
}

// DefaultEnv returns the real process environment.
func DefaultEnv() Env {
	isTTY := func(f *os.File) func() bool {
		return func() bool {
			return term.IsTerminal(int(f.Fd()))
		}
	}
	return Env{
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		StdoutTTY: isTTY(os.Stdout),
		StderrTTY: isTTY(os.Stderr),
		StdinTTY:  isTTY(os.Stdin),
		Getenv:    os.Getenv,
		HomeDir:   os.UserHomeDir,
		Sleep:     sleepWithContext,
		Now:       time.Now,
	}
}

func (e Env) withDefaults() Env {
	defaults := DefaultEnv()
	if e.Stdin == nil {
		e.Stdin = defaults.Stdin
	}
	if e.Stdout == nil {
		e.Stdout = defaults.Stdout
	}
	if e.Stderr == nil {
		e.Stderr = defaults.Stderr
	}
	if e.StdoutTTY == nil {
		e.StdoutTTY = defaults.StdoutTTY
	}
	if e.StderrTTY == nil {
		e.StderrTTY = defaults.StderrTTY
	}
	if e.StdinTTY == nil {
		e.StdinTTY = defaults.StdinTTY
	}
	if e.Getenv == nil {
		e.Getenv = defaults.Getenv
	}
	if e.HomeDir == nil {
		e.HomeDir = defaults.HomeDir
	}
	if e.Sleep == nil {
		e.Sleep = defaults.Sleep
	}
	if e.Now == nil {
		e.Now = defaults.Now
	}
	return e
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Run executes one CLI invocation and returns its deterministic exit code.
func Run(ctx context.Context, args []string, env Env) int {
	env = env.withDefaults()
	fallback := globalFlags{}
	for _, arg := range args {
		switch arg {
		case "--json":
			fallback.JSON = true
		case "--ndjson":
			fallback.NDJSON = true
		}
	}
	globals, code, err := runCommand(ctx, args, env)
	if err != nil {
		if !globals.JSON && !globals.NDJSON {
			globals.JSON = fallback.JSON
			globals.NDJSON = fallback.NDJSON
		}
		return emitError(env, globals, err)
	}
	return code
}

type errorEnvelope struct {
	Error  string `json:"error"`
	Code   int    `json:"code"`
	Status int    `json:"status,omitempty"`
}

func emitError(env Env, globals globalFlags, err error) int {
	code, status := exitCodeFor(err)
	structured := globals.JSON || globals.NDJSON || !env.StdoutTTY() || !env.StderrTTY()
	if structured {
		raw, marshalErr := json.Marshal(errorEnvelope{Error: err.Error(), Code: code, Status: status})
		if marshalErr != nil {
			fmt.Fprintf(env.Stderr, "{\"error\":%q,\"code\":%d}\n", err.Error(), code)
		} else {
			fmt.Fprintln(env.Stderr, string(raw))
		}
		return code
	}
	if status != 0 {
		fmt.Fprintf(env.Stderr, "edition: %s (HTTP %d)\n", err.Error(), status)
	} else {
		fmt.Fprintf(env.Stderr, "edition: %s\n", err.Error())
	}
	return code
}

type commandRunner struct {
	ctx     context.Context
	env     Env
	globals globalFlags
}

func (r *commandRunner) client() (*Client, error) {
	timeout, err := parseTimeout(r.globals.Timeout)
	if err != nil {
		return nil, err
	}
	cfg, err := resolveServer(r.env, r.globals)
	if err != nil {
		return nil, err
	}
	return newClient(cfg, timeout), nil
}

func (r *commandRunner) serverConfig() (serverConfig, error) {
	if _, err := parseTimeout(r.globals.Timeout); err != nil {
		return serverConfig{}, err
	}
	return resolveServer(r.env, r.globals)
}

func (r *commandRunner) emit(raw []byte, compact bool) error {
	return emitPayload(r.env, r.globals, raw, compact)
}

func (r *commandRunner) emitValue(value any, compact bool) error {
	return emitValue(r.env, r.globals, value, compact)
}

func runCommand(ctx context.Context, args []string, env Env) (globalFlags, int, error) {
	leading, command, rest, err := splitCommand(args)
	if err != nil {
		return globalFlags{}, 0, err
	}
	leadingParsed, err := parseFlagArgs(leading, globalFlagDefs)
	if err != nil {
		return globalFlags{}, 0, err
	}
	if command == "" {
		if leadingParsed.bools["help"] || len(args) == 0 {
			printTopLevelUsage(env.Stdout)
			return globalsFromParsed(leadingParsed), 0, nil
		}
		printTopLevelUsage(env.Stdout)
		return globalsFromParsed(leadingParsed), 0, nil
	}

	if command == "help" {
		return runHelpCommand(env, leadingParsed, rest)
	}

	spec := findRootCommand(command)
	if spec == nil {
		return globalFlags{}, 0, usageErrorf("unknown command %q", command)
	}

	sub, remaining, err := resolveSubcommand(rest, spec)
	if err != nil {
		return globalFlags{}, 0, err
	}

	cmdFlags := spec.Flags
	if sub != nil {
		cmdFlags = sub.Flags
	}
	defs := combinedFlagDefs(cmdFlags)
	parsed, err := parseFlagArgs(remaining, defs)
	if err != nil {
		return globalFlags{}, 0, err
	}
	combined := newParsedFlags()
	combined.merge(leadingParsed)
	combined.merge(parsed)
	globals := globalsFromParsed(combined)

	helpPath := []string{spec.Name}
	if sub != nil {
		helpPath = append(helpPath, sub.Name)
	}
	if globals.Help {
		printCommandHelp(env.Stdout, chooseHelpSpec(spec, sub), helpPath)
		return globals, 0, nil
	}
	if sub == nil && len(spec.Subcommands) > 0 && spec.DefaultSub == "" && spec.Name != "stream" {
		return globals, 0, usageErrorf("command %q requires a subcommand (%s)", spec.Name, subcommandNames(spec))
	}

	runner := &commandRunner{ctx: ctx, env: env, globals: globals}
	subName := ""
	if sub != nil {
		subName = sub.Name
	}

	switch spec.Name {
	case "auth":
		err = runner.runAuth(subName, combined)
	case "health":
		err = runner.runHealth(combined)
	case "save":
		err = runner.runSave(combined)
	case "saved":
		err = runner.runSaved(subName, combined)
	case "edition":
		err = runner.runEdition(subName, combined)
	case "latest":
		err = runner.runEditionLatest(combined)
	case "stream":
		err = runner.runStream(subName, combined)
	case "search":
		err = runner.runSearch(combined)
	case "article":
		err = runner.runArticle(subName, combined)
	case "cluster":
		err = runner.runCluster(subName, combined)
	case "feedback":
		err = runner.runFeedback(combined)
	case "coverage":
		err = runner.runCoverage(subName, combined)
	case "compare":
		err = runner.runCompare(combined)
	case "feeds":
		err = runner.runFeeds(subName, combined)
	case "topics":
		err = runner.runTopics(subName, combined)
	case "prompts":
		err = runner.runPrompts(subName, combined)
	case "schema":
		return globals, 0, writeSchema(runner)
	case "agent-guide":
		return globals, 0, writeAgentGuide(runner)
	default:
		err = usageErrorf("unknown command %q", spec.Name)
	}
	if err != nil {
		return globals, 0, err
	}
	return globals, 0, nil
}

func writeSchema(r *commandRunner) error {
	raw, err := json.Marshal(buildSchema())
	if err != nil {
		return fmt.Errorf("encode schema: %w", err)
	}
	_, err = fmt.Fprintf(r.env.Stdout, "%s\n", raw)
	return err
}

func writeAgentGuide(r *commandRunner) error {
	_, err := io.WriteString(r.env.Stdout, agentGuide)
	return err
}

func chooseHelpSpec(parent, sub *cmdSpec) *cmdSpec {
	if sub != nil {
		return sub
	}
	return parent
}

func subcommandNames(spec *cmdSpec) string {
	names := make([]string, 0, len(spec.Subcommands))
	for _, sub := range spec.Subcommands {
		names = append(names, sub.Name)
	}
	return strings.Join(names, ", ")
}

func runHelpCommand(env Env, leading *parsedFlags, rest []string) (globalFlags, int, error) {
	parsed, err := parseFlagArgs(rest, globalFlagDefs)
	if err != nil {
		return globalsFromParsed(leading), 0, err
	}
	combined := newParsedFlags()
	combined.merge(leading)
	combined.merge(parsed)
	globals := globalsFromParsed(combined)
	if len(parsed.positionals) == 0 {
		printTopLevelUsage(env.Stdout)
		return globals, 0, nil
	}
	spec := findHelpSpec(parsed.positionals)
	if spec == nil {
		return globals, 0, usageErrorf("unknown command %q", strings.Join(parsed.positionals, " "))
	}
	printCommandHelp(env.Stdout, spec, parsed.positionals)
	return globals, 0, nil
}

// splitCommand extracts leading global flags before the top-level command.
func splitCommand(args []string) (leading []string, command string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return leading, args[i+1], args[i+2:], nil
			}
			return leading, "", nil, nil
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			return leading, arg, args[i+1:], nil
		}
		ok, consumesValue := isGlobalFlagToken(arg)
		if !ok {
			return nil, "", nil, usageErrorf("unknown flag %s", arg)
		}
		leading = append(leading, arg)
		if consumesValue {
			if i+1 >= len(args) {
				return nil, "", nil, usageErrorf("flag %s requires a value", arg)
			}
			i++
			leading = append(leading, args[i])
		}
	}
	return leading, "", nil, nil
}

// resolveSubcommand finds the subcommand token while allowing global and
// command flags to appear before it.
func resolveSubcommand(rest []string, spec *cmdSpec) (*cmdSpec, []string, error) {
	union := combinedFlagDefs(append(append([]flagDef{}, spec.Flags...), allSubFlags(spec)...))
	tokenKinds := make(map[string]flagDef, len(union))
	for _, def := range union {
		tokenKinds[def.token] = def
	}
	posIndex := -1
	posToken := ""
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if arg == "--" {
			if i+1 < len(rest) {
				posIndex = i + 1
				posToken = rest[i+1]
			}
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			posIndex = i
			posToken = arg
			break
		}
		token := arg
		hasInline := false
		if idx := strings.IndexByte(arg, '='); idx >= 0 && strings.HasPrefix(arg, "--") {
			token = arg[:idx]
			hasInline = true
		}
		def, ok := tokenKinds[token]
		if !ok {
			return nil, nil, usageErrorf("unknown flag %s", token)
		}
		if def.kind != flagBool && !hasInline {
			if i+1 >= len(rest) {
				return nil, nil, usageErrorf("flag %s requires a value", token)
			}
			i++
		}
	}
	if posIndex < 0 {
		if len(spec.Subcommands) > 0 && hasHelpFlag(rest) {
			return nil, rest, nil
		}
		if spec.DefaultSub != "" {
			return spec.subcommand(spec.DefaultSub), rest, nil
		}
		return nil, rest, nil
	}
	if sub := spec.subcommand(posToken); sub != nil {
		remaining := make([]string, 0, len(rest)-1)
		remaining = append(remaining, rest[:posIndex]...)
		remaining = append(remaining, rest[posIndex+1:]...)
		return sub, remaining, nil
	}
	if spec.DefaultSub != "" {
		return spec.subcommand(spec.DefaultSub), rest, nil
	}
	if len(spec.Subcommands) == 0 || spec.Name == "stream" {
		return nil, rest, nil
	}
	return nil, nil, usageErrorf("unknown subcommand %q for %q (expected one of %s)", posToken, spec.Name, subcommandNames(spec))
}

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

func allSubFlags(spec *cmdSpec) []flagDef {
	var flags []flagDef
	for _, sub := range spec.Subcommands {
		flags = append(flags, sub.Flags...)
		flags = append(flags, allSubFlags(sub)...)
	}
	return flags
}

// combinedFlagDefs layers command flags over global flags, letting a command
// flag intentionally claim a token such as --url while keeping its own key.
func combinedFlagDefs(cmdFlags []flagDef) []flagDef {
	overridden := make(map[string]struct{}, len(cmdFlags))
	for _, def := range cmdFlags {
		overridden[def.token] = struct{}{}
	}
	out := make([]flagDef, 0, len(globalFlagDefs)+len(cmdFlags))
	for _, def := range globalFlagDefs {
		if _, ok := overridden[def.token]; ok {
			continue
		}
		out = append(out, def)
	}
	out = append(out, cmdFlags...)
	return out
}

func positionalID(flags *parsedFlags, index int, name string) (int64, error) {
	if len(flags.positionals) <= index {
		return 0, usageErrorf("missing %s", name)
	}
	raw := flags.positionals[index]
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, usageErrorf("invalid %s %q", name, raw)
	}
	return id, nil
}

func requireNoExtraPositionals(flags *parsedFlags, allowed int) error {
	if len(flags.positionals) > allowed {
		return usageErrorf("unexpected argument %q", flags.positionals[allowed])
	}
	return nil
}

func collectIDs(env Env, flags *parsedFlags) ([]int64, error) {
	ids := make([]int64, 0, len(flags.positionals))
	readStdin := false
	explicitDash := false
	for _, arg := range flags.positionals {
		if arg == "-" {
			readStdin = true
			explicitDash = true
			continue
		}
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 {
			return nil, usageErrorf("invalid id %q", arg)
		}
		ids = append(ids, id)
	}
	if len(flags.positionals) == 0 && !explicitDash {
		if env.StdinTTY() {
			return nil, usageErrorf("no IDs provided")
		}
		readStdin = true
	}
	if readStdin {
		data, err := io.ReadAll(env.Stdin)
		if err != nil {
			return nil, fmt.Errorf("read IDs from stdin: %w", err)
		}
		for _, field := range strings.Fields(string(data)) {
			id, err := strconv.ParseInt(field, 10, 64)
			if err != nil || id <= 0 {
				return nil, usageErrorf("invalid id %q on stdin", field)
			}
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, usageErrorf("no IDs provided")
	}
	return ids, nil
}

func readInputFile(env Env, path string) ([]byte, error) {
	if path == "-" {
		data, err := io.ReadAll(env.Stdin)
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

func int64FromParsed(flags *parsedFlags, key string) int64 {
	value, ok := flags.values[key]
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func boolStringFlag(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, usageErrorf("invalid boolean %q: use true or false", raw)
	}
}
