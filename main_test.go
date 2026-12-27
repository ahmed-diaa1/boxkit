package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stub writes a fake tool. The tools boxkit runs are real programs, so the way
// to test the runner is to give it programs whose answers are known.
func stub(t *testing.T, dir, name, body string) {
	t.Helper()
	script := "#!/bin/sh\n" + body + "\n"
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// stubAll writes every tool with an answer shaped like the real one.
func stubAll(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stub(t, dir, "boxline", `echo '{"tool":"boxline","events":[{"time":"2026-12-17T09:00:00Z"},{"time":"2026-12-17T10:00:00Z"}]}'`)
	stub(t, dir, "persist", `echo '{"tool":"persist","entries":[{"kind":"cron"}]}'`)
	stub(t, dir, "gaps", `echo '{"tool":"gaps","checks":16,"answered":11,"gaps":[{"kind":"check skipped"},{"kind":"not root"}]}'`)
	stub(t, dir, "exposed", `echo '{"tool":"exposed","sockets":[{"port":22},{"port":5432}]}'`)
	stub(t, dir, "privmap", `echo '{"tool":"privmap","paths":[{"who":"root","how":"uid 0"}]}'`)
	stub(t, dir, "oddbox", `echo '{"tool":"oddbox","findings":[{"host":"db1","score":3}]}'`)
	return dir
}

// bundle writes a bundle whose manifest is enough for boxkit to read the host
// and the collection time. The tools do the rest.
func bundle(t *testing.T, host string) string {
	t.Helper()
	m := map[string]any{
		"format_version": 1,
		"tool":           "boxtriage",
		"version":        "0.1.0",
		"started":        time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		"host":           map[string]any{"hostname": host},
	}
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(blob)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(blob); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), host+".tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errw bytes.Buffer
	code := run(args, &out, &errw)
	return code, out.String(), errw.String()
}

func sections(rep Report) map[string]Section {
	m := map[string]Section{}
	for _, s := range rep.Sections {
		m[s.Name] = s
	}
	return m
}

func TestEveryToolRunsOncePerBundle(t *testing.T) {
	dir := stubAll(t)
	b := bundle(t, "web1")

	code, out, errw := runCLI(t, "-bin", dir, "-json", b)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errw)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("the report does not parse: %v\n%s", err, out)
	}
	if rep.Tool != "boxkit" || len(rep.Bundles) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if rep.Bundles[0].Host != "web1" {
		t.Errorf("host = %q", rep.Bundles[0].Host)
	}

	secs := sections(rep)
	for _, name := range []string{"timeline", "persistence", "gaps", "exposed", "rootpaths"} {
		s, ok := secs[name]
		if !ok {
			t.Errorf("the report has no %s section", name)
			continue
		}
		if s.State != "ok" {
			t.Errorf("%s state = %q (%s)", name, s.State, s.Error)
		}
		if len(s.Data) == 0 {
			t.Errorf("%s carries no answer", name)
		}
	}
	if f, ok := secs["fleet"]; !ok || f.State != "skipped" {
		t.Errorf("one bundle should skip the fleet section: %+v", f)
	}
}

func TestMissingToolIsReportedNotSkipped(t *testing.T) {
	dir := stubAll(t)
	if err := os.Remove(filepath.Join(dir, "gaps")); err != nil {
		t.Fatal(err)
	}
	b := bundle(t, "web1")

	code, out, _ := runCLI(t, "-bin", dir, "-json", b)
	if code != exitOK {
		t.Fatalf("exit %d, want a report anyway", code)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	s := sections(rep)["gaps"]
	if s.State != "missing" {
		t.Fatalf("a missing tool was not reported as missing: %+v", s)
	}
	if !strings.Contains(s.Error, "not installed") {
		t.Errorf("error = %q", s.Error)
	}
	var found bool
	for _, tool := range rep.Tools {
		if tool.Name == "gaps" && !tool.Found {
			found = true
		}
	}
	if !found {
		t.Errorf("the tool list does not say gaps was missing: %+v", rep.Tools)
	}
}

func TestFailingToolDoesNotStopTheReport(t *testing.T) {
	dir := stubAll(t)
	stub(t, dir, "privmap", `echo "cannot read the bundle" >&2; exit 1`)
	b := bundle(t, "web1")

	code, out, _ := runCLI(t, "-bin", dir, "-json", b)
	if code != exitOK {
		t.Fatalf("exit %d, want a report anyway", code)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	secs := sections(rep)
	if secs["rootpaths"].State != "failed" {
		t.Errorf("rootpaths = %+v", secs["rootpaths"])
	}
	if !strings.Contains(secs["rootpaths"].Error, "cannot read the bundle") {
		t.Errorf("the tool's own error was dropped: %q", secs["rootpaths"].Error)
	}
	if secs["timeline"].State != "ok" {
		t.Error("a failing tool stopped the sections after it")
	}
}

func TestAToolThatAnswersWithJunkIsFailed(t *testing.T) {
	dir := stubAll(t)
	stub(t, dir, "persist", `echo "this is not json"`)
	b := bundle(t, "web1")

	_, out, _ := runCLI(t, "-bin", dir, "-json", b)
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	s := sections(rep)["persistence"]
	if s.State != "failed" || !strings.Contains(s.Error, "not JSON") {
		t.Errorf("persistence = %+v", s)
	}
}

func TestFleetRunsOnlyWithThreeBundles(t *testing.T) {
	dir := stubAll(t)
	a, b, c := bundle(t, "web1"), bundle(t, "web2"), bundle(t, "web3")

	_, out, _ := runCLI(t, "-bin", dir, "-json", a, b, c)
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	secs := sections(rep)
	if secs["fleet"].State != "ok" {
		t.Fatalf("three bundles did not produce a fleet section: %+v", secs["fleet"])
	}
	// Five sections per bundle plus one fleet section.
	if len(rep.Sections) != 16 {
		t.Errorf("%d sections for three bundles, want 16", len(rep.Sections))
	}
}

func TestToolsGetTheBundleAndTheJSONFlag(t *testing.T) {
	dir := t.TempDir()
	stub(t, dir, "boxline", `echo "{\"tool\":\"boxline\",\"events\":[],\"argv\":\"$*\"}"`)
	b := bundle(t, "web1")

	_, out, _ := runCLI(t, "-bin", dir, "-only", "timeline", "-json", b)
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Argv string `json:"argv"`
	}
	if err := json.Unmarshal(rep.Sections[0].Data, &probe); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(probe.Argv, b) {
		t.Errorf("the tool was not given the bundle: %q", probe.Argv)
	}
	if !strings.Contains(probe.Argv, "-json") {
		t.Errorf("the tool was not asked for JSON: %q", probe.Argv)
	}
}

func TestOnlyNarrowsTheReport(t *testing.T) {
	dir := stubAll(t)
	b := bundle(t, "web1")

	code, out, _ := runCLI(t, "-bin", dir, "-only", "gaps", "-json", b)
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	var rep Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Sections) != 1 || rep.Sections[0].Name != "gaps" {
		t.Fatalf("-only kept %+v", rep.Sections)
	}

	if code, _, errw := runCLI(t, "-bin", dir, "-only", "nonsense", b); code != exitProblem {
		t.Errorf("a section that does not exist exit %d, want %d (%s)", code, exitProblem, errw)
	}
}

func TestTextReportSaysWhatEachSectionFound(t *testing.T) {
	dir := stubAll(t)
	b := bundle(t, "web1")

	code, out, errw := runCLI(t, "-bin", dir, b)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errw)
	}
	for _, want := range []string{
		"== timeline",
		"2 events in time order",
		"1 entry that starts by itself",
		"2 gaps, 11 of 16 checks answered",
		"2 sockets listening",
		"1 path to root",
		"skipped:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the text report is missing %q:\n%s", want, out)
		}
	}
}

func TestListAndBadCommandLines(t *testing.T) {
	code, out, _ := runCLI(t, "-list")
	if code != exitOK {
		t.Fatalf("-list exit %d", code)
	}
	for _, want := range []string{"timeline", "persistence", "gaps", "exposed", "rootpaths", "fleet"} {
		if !strings.Contains(out, want) {
			t.Errorf("-list does not mention %q", want)
		}
	}

	if code, _, _ := runCLI(t); code != exitProblem {
		t.Error("no arguments should be a usage error")
	}
	plain := filepath.Join(t.TempDir(), "notes.tar.gz")
	if err := os.WriteFile(plain, []byte("not a bundle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errw := runCLI(t, "-bin", t.TempDir(), plain); code != exitProblem {
		t.Errorf("a file that is not a bundle exit %d, want %d (%s)", code, exitProblem, errw)
	}
}
