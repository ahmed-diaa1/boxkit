// Command boxkit runs the boxtriage tool set over a bundle and prints one
// report.
//
// By now the answers to a bundle are spread over six commands: what happened
// (boxline), what survives a reboot (persist), what could not be seen (gaps),
// what is exposed (exposed), who can become root (privmap), and which host in a
// fleet is unlike the rest (oddbox). Each one is worth running on its own, and
// none of them is the picture.
//
// boxkit is a runner, not a rewrite. It executes those tools as they are, in a
// fixed order, and puts their answers in one place. A tool that is not
// installed is reported as missing instead of being skipped quietly, because a
// report that silently drops a section is worse than no report.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const version = "0.1.0"

const (
	exitOK      = 0
	exitProblem = 2
)

// Section is one tool and the answer it gave.
type Section struct {
	Name   string          `json:"name"`
	Tool   string          `json:"tool"`
	Bundle string          `json:"bundle,omitempty"`
	State  string          `json:"state"` // "ok", "missing", "failed"
	Error  string          `json:"error,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// ToolInfo is what boxkit found when it looked for a tool.
type ToolInfo struct {
	Name  string `json:"name"`
	Found bool   `json:"found"`
	Path  string `json:"path,omitempty"`
	For   string `json:"for"`
}

// Report is the whole answer.
type Report struct {
	Tool     string     `json:"tool"`
	Version  string     `json:"version"`
	Bundles  []Bundle   `json:"bundles"`
	Tools    []ToolInfo `json:"tools"`
	Sections []Section  `json:"sections"`
}

// Bundle is one bundle named on the command line.
type Bundle struct {
	Path      string `json:"path"`
	Host      string `json:"host,omitempty"`
	Collected string `json:"collected,omitempty"`
}

// The tools, in the order a reader wants them: what happened, what is
// installed to keep happening, what could not be seen, what is listening, who
// can become root. oddbox is not here because it is not a per-bundle question.
var perBundle = []struct {
	name    string
	tool    string
	forWhat string
}{
	{"timeline", "boxline", "what happened, in order"},
	{"persistence", "persist", "what starts by itself"},
	{"gaps", "gaps", "what the collection could not see"},
	{"exposed", "exposed", "which sockets are reachable off the host"},
	{"rootpaths", "privmap", "who can become root, and through what"},
}

const fleetTool = "oddbox"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("boxkit", flag.ContinueOnError)
	fs.SetOutput(errw)
	fs.Usage = func() {
		fmt.Fprint(errw, `boxkit `+version+`

Runs the boxtriage tool set over a bundle and prints one report.

  boxkit [-json] [-bin DIR] [-only NAME] bundle.tar.gz [more bundles]

  -json        one JSON object holding every tool's answer
  -bin DIR     where to look for the tools (default: PATH)
  -only NAME   only this section, repeatable: timeline, persistence, gaps,
               exposed, rootpaths, fleet
  -list        print the sections and the tool behind each, and stop

boxkit runs boxline, persist, gaps, exposed and privmap once per bundle, and
oddbox across the bundles when there are three or more. A tool that is not
installed is reported as missing, not skipped. Every tool refuses a bundle that
is not intact, so boxkit does not check that again.
`)
	}
	asJSON := fs.Bool("json", false, "one JSON object holding every answer")
	binDir := fs.String("bin", "", "where to look for the tools")
	showList := fs.Bool("list", false, "print the sections and the tool behind each")
	var only stringList
	fs.Var(&only, "only", "only this section, repeatable")

	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Fprintln(out, "boxkit "+version)
		return exitOK
	}
	if err := fs.Parse(reorder(args, map[string]bool{"-bin": true, "--bin": true, "-only": true, "--only": true})); err != nil {
		return exitProblem
	}

	if *showList {
		printList(out)
		return exitOK
	}
	if fs.NArg() == 0 {
		fs.Usage()
		fmt.Fprintln(errw, "boxkit: at least one bundle is needed")
		return exitProblem
	}
	for _, name := range only {
		if !knownSection(name) {
			fmt.Fprintf(errw, "boxkit: no section is called %q\n", name)
			return exitProblem
		}
	}

	var bundles []Bundle
	for _, p := range fs.Args() {
		b, err := readBundle(p)
		if err != nil {
			fmt.Fprintf(errw, "boxkit: %v\n", err)
			return exitProblem
		}
		bundles = append(bundles, b)
	}

	rep := Report{Tool: "boxkit", Version: version, Bundles: bundles}

	// Which tools exist is part of the report: a section that is missing
	// because the tool is not installed must not look like a clean result.
	look := func(name string) string {
		if *binDir != "" {
			p := filepath.Join(*binDir, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
			return ""
		}
		p, err := exec.LookPath(name)
		if err != nil {
			return ""
		}
		return p
	}

	for _, s := range perBundle {
		path := look(s.tool)
		rep.Tools = append(rep.Tools, ToolInfo{Name: s.tool, Found: path != "", Path: path, For: s.forWhat})
	}
	fleetPath := look(fleetTool)
	rep.Tools = append(rep.Tools, ToolInfo{Name: fleetTool, Found: fleetPath != "", Path: fleetPath, For: "which host in a fleet is unlike the rest"})

	want := func(name string) bool {
		if len(only) == 0 {
			return true
		}
		for _, o := range only {
			if o == name {
				return true
			}
		}
		return false
	}

	for _, b := range bundles {
		for _, s := range perBundle {
			if !want(s.name) {
				continue
			}
			rep.Sections = append(rep.Sections, runTool(s.name, s.tool, look(s.tool), []string{b.Path}))
		}
	}

	// A fleet is three bundles or more, which is oddbox's own rule. Running it
	// on two would produce a section that says nothing, so boxkit says that.
	if want("fleet") {
		if len(bundles) >= 3 {
			paths := make([]string, 0, len(bundles))
			for _, b := range bundles {
				paths = append(paths, b.Path)
			}
			rep.Sections = append(rep.Sections, runTool("fleet", fleetTool, fleetPath, paths))
		} else {
			rep.Sections = append(rep.Sections, Section{
				Name:  "fleet",
				Tool:  fleetTool,
				State: "skipped",
				Error: fmt.Sprintf("%s: a fleet comparison needs three or more", plural(len(bundles), "bundle")),
			})
		}
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitProblem
		}
		return exitOK
	}
	printReport(out, rep)
	return exitOK
}

// runTool runs one tool with -json and keeps what it said. A tool that is not
// installed, exits non-zero, or answers with something that is not JSON becomes
// a section that says so, and the rest of the report still happens.
func runTool(section, tool, path string, args []string) Section {
	sec := Section{Name: section, Tool: tool}
	if len(args) > 0 {
		sec.Bundle = args[0]
	}
	if path == "" {
		sec.State = "missing"
		sec.Error = tool + " is not installed, so this section is empty"
		return sec
	}

	cmd := exec.Command(path, append(args, "-json")...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		sec.State = "failed"
		sec.Error = strings.TrimSpace(stderr.String())
		if sec.Error == "" {
			sec.Error = err.Error()
		}
		return sec
	}
	if !json.Valid(stdout.Bytes()) {
		sec.State = "failed"
		sec.Error = tool + " answered with something that is not JSON"
		return sec
	}
	sec.State = "ok"
	sec.Data = json.RawMessage(bytes.TrimSpace(stdout.Bytes()))
	return sec
}

// readBundle reads only what the report needs from a manifest. The tools do the
// integrity check; doing it again here would be a second opinion nobody asked
// for.
func readBundle(p string) (Bundle, error) {
	b := Bundle{Path: p}
	f, err := os.Open(p)
	if err != nil {
		return b, err
	}
	defer f.Close()

	data, err := readManifest(f)
	if err != nil {
		return b, fmt.Errorf("%s is not a boxtriage bundle: %v", p, err)
	}
	var m struct {
		Host struct {
			Hostname string `json:"hostname"`
		} `json:"host"`
		Started time.Time `json:"started"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return b, fmt.Errorf("%s has a manifest that is not JSON: %v", p, err)
	}
	b.Host = m.Host.Hostname
	if !m.Started.IsZero() {
		b.Collected = m.Started.UTC().Format(time.RFC3339)
	}
	return b, nil
}

func printReport(w io.Writer, rep Report) {
	fmt.Fprintf(w, "boxkit %s\n", version)
	for _, b := range rep.Bundles {
		fmt.Fprintf(w, "bundle  %s  host %s  collected %s\n", b.Path, orUnknown(b.Host), orUnknown(b.Collected))
	}

	var missing []string
	for _, t := range rep.Tools {
		if !t.Found {
			missing = append(missing, t.Name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(w, "tools   missing: %s\n", strings.Join(missing, ", "))
	} else {
		fmt.Fprintf(w, "tools   all %d found\n", len(rep.Tools))
	}

	for _, s := range rep.Sections {
		fmt.Fprintf(w, "\n== %s  (%s)\n", s.Name, s.Tool)
		switch s.State {
		case "ok":
			fmt.Fprintf(w, "%s\n", summarise(s))
		case "missing":
			fmt.Fprintf(w, "not run: %s\n", s.Error)
		case "skipped":
			fmt.Fprintf(w, "skipped: %s\n", s.Error)
		default:
			fmt.Fprintf(w, "failed: %s\n", s.Error)
		}
	}

	fmt.Fprintf(w, "\nevery section is one of the tools in this set, run as it is. Run one on its own\n"+
		"for the full output: boxline, persist, gaps, exposed, privmap, oddbox.\n")
}

// summarise pulls one line out of a tool's JSON, so the text report says what
// the section found without repeating the whole tool.
func summarise(s Section) string {
	var probe struct {
		Events   []json.RawMessage `json:"events"`
		Entries  []json.RawMessage `json:"entries"`
		Gaps     []json.RawMessage `json:"gaps"`
		Sockets  []json.RawMessage `json:"sockets"`
		Paths    []json.RawMessage `json:"paths"`
		Counts   map[string]int    `json:"counts"`
		Checks   int               `json:"checks"`
		Answered int               `json:"answered"`
		Findings []struct {
			Host  string `json:"host"`
			Score int    `json:"score"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(s.Data, &probe); err != nil {
		return "the tool's answer could not be read: " + err.Error()
	}
	switch s.Name {
	case "timeline":
		return fmt.Sprintf("%s in time order", plural(len(probe.Events), "event"))
	case "persistence":
		if len(probe.Entries) == 1 {
			return "1 entry that starts by itself"
		}
		return fmt.Sprintf("%s that start by themselves", plural(len(probe.Entries), "entry"))
	case "gaps":
		return fmt.Sprintf("%s, %d of %d checks answered", plural(len(probe.Gaps), "gap"), probe.Answered, probe.Checks)
	case "exposed":
		return fmt.Sprintf("%s listening", plural(len(probe.Sockets), "socket"))
	case "rootpaths":
		return fmt.Sprintf("%s to root", plural(len(probe.Paths), "path"))
	case "fleet":
		if len(probe.Findings) == 0 {
			return "no host stands out"
		}
		top := probe.Findings[0]
		return fmt.Sprintf("%s stands out (%d lines)", top.Host, top.Score)
	}
	return "ok"
}

// readManifest pulls manifest.json out of a bundle and reads nothing else: the
// tools do the full read, and each of them checks the hashes.
func readManifest(r io.Reader) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("no manifest.json in it")
		}
		if hdr.Name != "manifest.json" {
			continue
		}
		return io.ReadAll(tr)
	}
}

func printList(w io.Writer) {
	fmt.Fprintf(w, "boxkit %s\n\n", version)
	for _, s := range perBundle {
		fmt.Fprintf(w, "%-12s %-10s %s\n", s.name, s.tool, s.forWhat)
	}
	fmt.Fprintf(w, "%-12s %-10s %s\n", "fleet", fleetTool, "which host in a fleet is unlike the rest (three bundles or more)")
}

func knownSection(name string) bool {
	if name == "fleet" {
		return true
	}
	for _, s := range perBundle {
		if s.name == name {
			return true
		}
	}
	return false
}

// plural prints a count with its noun, so the report never says "1 sockets".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	switch {
	case strings.HasSuffix(noun, "y"):
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(noun, "y"))
	default:
		return fmt.Sprintf("%d %ss", n, noun)
	}
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// reorder moves flags to the front so they may follow the bundle arguments.
func reorder(args []string, withValue map[string]bool) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if withValue[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		rest = append(rest, a)
	}
	return append(flags, rest...)
}
