package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullScanCacheReuseAndInvalidation(t *testing.T) {
	root := initRepository(t)
	writeTestFile(t, root, "tracked.txt", "SECRET")
	runTestGit(t, root, "add", "tracked.txt")
	gitOutput := func(args ...string) string {
		t.Helper()
		output, err := runGitLsFiles(context.Background(), root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(output))
	}
	tree := gitOutput("write-tree")
	commit := func(args ...string) {
		t.Helper()
		head := gitOutput(append([]string{
			"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgSign=false", "commit-tree", tree,
		}, args...)...)
		runTestGit(t, root, "-c", "core.hooksPath=.git/no-hooks", "update-ref", "HEAD", head)
	}
	commit("-m", "Add tracked file")

	const password = "test-password"
	dependencies := testAppDependencies(t, "VERSION=1.0\nSIGNATURE=SECRET\n", password)
	run := func(wantExit exitStatus, wantHit bool, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		exit := runWithDependencies(context.Background(), args, &stdout, &stderr, dependencies)
		gotHit := strings.Contains(stdout.String(), "TEXT: Using the cached scan result.")
		if gotHit != wantHit || exit != wantExit || stderr.Len() != 0 {
			t.Fatalf("exit = %d, cache hit = %t, want exit = %d, cache hit = %t; stdout = %q; stderr = %q",
				exit, gotHit, wantExit, wantHit, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	first := run(exitFindings, false, root)
	second := run(exitFindings, true, root)
	finding := `JSON: {"type":"found","key":"SIGNATURE","found":"SECRET","line":1,"file":"tracked.txt"}`
	if !strings.Contains(first, finding) || !strings.Contains(second, finding) {
		t.Fatalf("expected finding %q before and after cache reuse; first = %q; second = %q", finding, first, second)
	}
	cachePath := filepath.Join(root, ".qubership", scanCacheName)
	cache, err := os.ReadFile(cachePath)
	if err != nil || bytes.Contains(cache, []byte("SECRET")) {
		t.Fatalf("cache must be readable and omit plaintext matches; read error = %v", err)
	}
	var envelope scanCache
	if err := json.Unmarshal(cache, &envelope); err != nil {
		t.Fatal(err)
	}
	decrypted, err := decryptDictionary([]byte(envelope.Result), password)
	if err != nil {
		t.Fatalf("cache result cannot be decrypted in dictionary format: %v", err)
	}
	var saved cachedScanResult
	if err := json.Unmarshal(decrypted, &saved); err != nil || !strings.Contains(saved.Output, finding) {
		t.Fatalf("decoded result = %#v, want finding %q; decode error = %v", saved, finding, err)
	}

	list := writeTestFile(t, t.TempDir(), "files.txt", "tracked.txt\n")
	run(exitFindings, false, root, list)
	patch := writeTestFile(t, t.TempDir(), additionsPatchName,
		"diff --git a/patch.txt b/patch.txt\n--- a/patch.txt\n+++ b/patch.txt\n@@ -0,0 +1,1 @@\n+SECRET\n")
	run(exitFindings, false, root, patch)
	afterList, err := os.ReadFile(cachePath)
	if err != nil || !bytes.Equal(cache, afterList) {
		t.Fatalf("list or patch scan changed the full scan cache; read error = %v", err)
	}

	envelope.Result = "AA=="
	metadata, err := json.Marshal(envelope.scanCacheKey)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Integrity = newScanCacheCipher(password).authenticate(metadata, envelope.Result)
	invalid, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, ".qubership/"+scanCacheName, string(invalid))
	run(exitFindings, false, root)
	run(exitFindings, true, root)

	commit("-p", gitOutput("rev-parse", "HEAD"), "-m", "Change HEAD")
	run(exitFindings, false, root)
	writeTestFile(t, root, "tracked.txt", "PUBLIC")
	run(exitClean, false, root)
	run(exitClean, true, root)
	writeTestFile(t, root, "untracked.txt", "SECRET")
	run(exitFindings, false, root)
	run(exitFindings, true, root)

	dependencies = testAppDependencies(t, "VERSION=2.0\nSIGNATURE=SECRET\n", password)
	run(exitFindings, false, root)
	run(exitFindings, true, root)
	run(exitFindings, false, "--mode=quick", root)
	run(exitFindings, true, "--mode=quick", root)

	writeTestFile(t, root, ".qubership/"+scanCacheName, "{")
	run(exitFindings, false, root)
	run(exitFindings, true, root)

	writeTestFile(t, root, ".git/info/exclude", "/.qubership/grand-report.json\n")
	writeGrandReport(t, root, `{"exclusions":[{"t-hash":"00000000","f-hash":"`+
		sha256Hex("untracked.txt")+`"}]}`)
	run(exitClean, false, root)
	run(exitClean, true, root)
}
