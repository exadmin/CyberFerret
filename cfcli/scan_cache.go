package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const scanCacheName = "cfcli-last-scan.json"
const scanCacheTempPattern = ".cfcli-last-scan-*.tmp"

type scanCacheKey struct {
	GitHash           string   `json:"git-hash"`
	DictionaryVersion string   `json:"dictionary-version"`
	WorkingTree       string   `json:"working-tree"`
	CLIVersion        string   `json:"cli-version"`
	Mode              scanMode `json:"mode"`
	Verbose           bool     `json:"verbose"`
	PrintDetails      bool     `json:"print-details"`
	Silent            bool     `json:"silent"`
	DetailsRoot       string   `json:"details-root,omitempty"`
}

type scanCache struct {
	scanCacheKey
	Result    string `json:"result"`
	Integrity []byte `json:"integrity"`
}

type scanCacheCipher struct {
	block             cipher.Block
	authenticationKey []byte
}

func newScanCacheCipher(password string) scanCacheCipher {
	key := dictionaryKey(password)
	block, _ := aes.NewCipher(key)
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, "cfcli-last-scan integrity")
	return scanCacheCipher{block: block, authenticationKey: mac.Sum(nil)}
}

func (c scanCacheCipher) authenticate(metadata []byte, result string) []byte {
	mac := hmac.New(sha256.New, c.authenticationKey)
	_, _ = mac.Write(metadata)
	_, _ = mac.Write([]byte{0})
	_, _ = io.WriteString(mac, result)
	return mac.Sum(nil)
}

type cachedScanResult struct {
	Output       string `json:"output"`
	Found        bool   `json:"found"`
	ScannedCount int    `json:"scanned-count"`
}

func scanRepository(
	ctx context.Context, parsed options, loaded dictionary, password string,
	output, warnings, information *lineOutput, stdout, stderr io.Writer,
) (scanResult, error) {
	reportProgress := func() error {
		return information.text("Scanning is in progress. Please wait.")
	}
	files, err := selectFiles(ctx, parsed.root, nil)
	if err != nil {
		_ = reportProgress()
		return scanResult{}, err
	}
	cachePath, err := filepath.Abs(filepath.Join(parsed.root, ".qubership", scanCacheName))
	if err != nil {
		return scanResult{}, err
	}
	verbose := parsed.verbose && !output.silent
	key := scanCacheKey{
		DictionaryVersion: loaded.version,
		CLIVersion:        appVersion, Mode: parsed.mode, Verbose: verbose,
		PrintDetails: parsed.mode == modeQuick && parsed.printDetails, Silent: output.silent,
	}
	if key.PrintDetails {
		key.DetailsRoot = filepath.Dir(filepath.Dir(cachePath))
	}
	key.GitHash, key.WorkingTree = repositoryScanState(ctx, parsed.root, files)
	var cacheCipher scanCacheCipher
	var metadata []byte
	directory, directoryErr := os.Lstat(filepath.Dir(cachePath))
	cacheDirectoryUsable := os.IsNotExist(directoryErr) || (directoryErr == nil && directory.IsDir())
	if cacheDirectoryUsable && key.GitHash != "" && key.WorkingTree != "" {
		cacheCipher = newScanCacheCipher(password)
		metadata, _ = json.Marshal(key)
		if cached, ok := readScanCache(cachePath, key, cacheCipher, metadata); ok {
			if err := information.text("Using the cached scan result."); err != nil {
				return scanResult{}, err
			}
			_, err := io.WriteString(stdout, cached.Output)
			return scanResult{found: cached.Found, scannedCount: cached.ScannedCount}, err
		}
	}

	if err := reportProgress(); err != nil {
		return scanResult{}, err
	}
	var recordedOutput, recordedWarnings bytes.Buffer
	if cacheCipher.block != nil {
		recordingOutput := newLineOutput(io.MultiWriter(stdout, &recordedOutput))
		recordingOutput.silent = output.silent
		output = recordingOutput
		warnings = newLineOutput(io.MultiWriter(stderr, &recordedWarnings))
	}
	exclusions := loadExclusions(parsed.root, warnings)
	result, err := scanFilesConfigured(
		parsed.root, files, loaded, parsed.mode, exclusions, verbose, parsed.printDetails, output, warnings,
	)
	if err != nil || cacheCipher.block == nil || recordedWarnings.Len() != 0 {
		return result, err
	}
	currentFiles, selectErr := selectFiles(ctx, parsed.root, nil)
	if selectErr != nil {
		return result, nil
	}
	head, tree := repositoryScanState(ctx, parsed.root, currentFiles)
	if head == key.GitHash && tree == key.WorkingTree {
		cached := cachedScanResult{Output: recordedOutput.String(), Found: result.found, ScannedCount: result.scannedCount}
		if err := writeScanCache(cachePath, key, cacheCipher, metadata, cached); err != nil {
			_ = warnings.text("Cannot save scan cache %q. The next scan may take longer. %v", cachePath, err)
		}
	}
	return result, nil
}

// repositoryScanState hashes the selected working-tree bytes, including untracked files.
// The exclusions report also affects the result when Git ignores it.
func repositoryScanState(ctx context.Context, root string, files []string) (string, string) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", ""
	}
	head, err := runGitLsFiles(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		ref, refErr := runGitLsFiles(ctx, root, "symbolic-ref", "--quiet", "HEAD")
		if refErr != nil {
			return "", ""
		}
		head = append([]byte("unborn:"), ref...)
	}
	hash := sha256.New()
	for _, path := range files {
		relativePath, err := filepath.Rel(root, path)
		if err != nil || !hashScanFile(hash, relativePath, path) {
			return "", ""
		}
	}
	report := filepath.Join(root, ".qubership", "grand-report.json")
	if _, err := os.Lstat(report); !os.IsNotExist(err) {
		if err != nil || !hashScanFile(hash, "", report) {
			return "", ""
		}
	}
	return strings.TrimSpace(string(head)), hex.EncodeToString(hash.Sum(nil))
}

func hashScanFile(destination io.Writer, relativePath, path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return false
	}
	// Git paths cannot contain NUL, and each content digest has a fixed length.
	_, _ = fmt.Fprintf(destination, "%s\x00", relativePath)
	_, _ = destination.Write(digest.Sum(nil))
	return true
}

func readScanCache(path string, key scanCacheKey, cacheCipher scanCacheCipher, metadata []byte) (cachedScanResult, bool) {
	var result cachedScanResult
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return result, false
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return result, false
	}
	var cache scanCache
	if json.Unmarshal(content, &cache) != nil || cache.scanCacheKey != key ||
		!hmac.Equal(cache.Integrity, cacheCipher.authenticate(metadata, cache.Result)) {
		return result, false
	}
	decoded, err := decryptDictionaryFormat([]byte(cache.Result), cacheCipher.block)
	ok := err == nil && json.Unmarshal(decoded, &result) == nil
	return result, ok
}

func writeScanCache(path string, key scanCacheKey, cacheCipher scanCacheCipher, metadata []byte, result cachedScanResult) error {
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	encrypted := encryptDictionaryFormat(payload, cacheCipher.block)
	cache := scanCache{
		scanCacheKey: key,
		Result:       encrypted,
		Integrity:    cacheCipher.authenticate(metadata, encrypted),
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, scanCacheTempPattern)
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	writeErr := json.NewEncoder(temporary).Encode(cache)
	closeErr := temporary.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return replaceFile(temporary.Name(), path)
}
