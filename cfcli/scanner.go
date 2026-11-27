package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// maxFindingsPerSignaturePerFile caps the found events one file may report for
// one signature key. Signatures that share a key share the cap. Allowed and
// excluded matches do not count against the cap.
const maxFindingsPerSignaturePerFile = 5

// finding is the JSON event carrying one signature match.
//
// Type is found, allowed, or excluded, and only a found event makes the scan
// report a failure. Line is the 1-based line where Found starts, and File is
// relative to the scan root with / separators.
type finding struct {
	Type  string `json:"type"`
	Key   string `json:"key"`
	Found string `json:"found"`
	Line  int    `json:"line"`
	File  string `json:"file"`
}

// excludedPathEvent is the JSON event for a file or folder the grand report
// excludes whole. A single match suppressed by an exact-text exclusion is
// reported as a [finding] with Type excluded instead.
type excludedPathEvent struct {
	Type string `json:"type"`
	File string `json:"file"`
}

// listPathEvent is the JSON event verbose mode emits for a folder or file before
// the scan reaches it. Exactly one of File and Folder is set, and a folder is
// reported once however many of its files follow.
type listPathEvent struct {
	Type   string `json:"type"`
	File   string `json:"file,omitempty"`
	Folder string `json:"folder,omitempty"`
}

// scanResult summarizes one scan pass.
//
// found is true when at least one match survived both the dictionary allowed
// list and the grand-report exclusions. scannedCount counts files whose content
// was scanned. It excludes files skipped by a path exclusion or read error.
// In quick mode it stops at the file holding the first finding.
type scanResult struct {
	found        bool
	scannedCount int
}

// A scan target reads a working-tree file or carries the added blocks from a Git patch.
type scanTarget struct {
	relativePath string
	filePath     string
	blocks       []scanBlock
}

type scanBlock struct {
	firstLine int
	content   []byte
}

func scanFiles(
	root string,
	files []string,
	loaded dictionary,
	mode scanMode,
	output, errors *lineOutput,
) (scanResult, error) {
	return scanFilesConfigured(root, files, loaded, mode, exclusionSet{}, false, false, output, errors)
}

func scanFilesWithExclusions(
	root string,
	files []string,
	loaded dictionary,
	mode scanMode,
	exclusions exclusionSet,
	output, errors *lineOutput,
) (scanResult, error) {
	return scanFilesConfigured(root, files, loaded, mode, exclusions, false, false, output, errors)
}

// scanFilesConfigured scans files for dictionary signature matches and reports
// them to output as JSON. files holds absolute paths under root, and root anchors
// the relative paths that appear in the events and in the exclusion lookups. A
// file that cannot be read produces a warning on errors and is not counted as
// scanned; the returned error covers only path resolution and failed writes.
//
// modeJSON also reports a match the dictionary allowed list or the grand report
// suppresses, then continues scanning that signature in the current file. modeQuick
// reports neither and continues scanning. It returns as soon as one
// match survives both, leaving the remaining files unread; printDetails then adds the
// copy-ready cfcli exclude commands for that match, and without it output
// carries a one-line hint. verbose emits a [listPathEvent] for each folder and
// file the scan walks, in either mode; a path the exclusions name is listed and
// then reported as an [excludedPathEvent], and below an excluded folder only
// such paths are listed.
func scanFilesConfigured(
	root string,
	files []string,
	loaded dictionary,
	mode scanMode,
	exclusions exclusionSet,
	verbose bool,
	printDetails bool,
	output, errors *lineOutput,
) (scanResult, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return scanResult{}, fmt.Errorf("resolve scan root %q: %w", root, err)
	}
	absoluteRoot = filepath.Clean(absoluteRoot)
	targets := make([]scanTarget, 0, len(files))
	for _, path := range files {
		relativePath, err := filepath.Rel(absoluteRoot, path)
		if err != nil {
			return scanResult{}, fmt.Errorf("make path %q relative to %q: %w", path, root, err)
		}
		targets = append(targets, scanTarget{relativePath: filepath.ToSlash(relativePath), filePath: path})
	}
	return scanTargets(root, targets, loaded, mode, exclusions, verbose, printDetails, output, errors)
}

func scanTargets(
	root string,
	targets []scanTarget,
	loaded dictionary,
	mode scanMode,
	exclusions exclusionSet,
	verbose bool,
	printDetails bool,
	output, errors *lineOutput,
) (scanResult, error) {
	foundAny := false
	scannedCount := 0
	emittedPathExclusions := make(map[string]struct{})
	emittedFolders := make(map[string]struct{})
	for _, target := range targets {
		relativePath := target.relativePath
		excludedPaths := exclusions.excludedPaths(relativePath)
		if verbose {
			excludedPathSet := make(map[string]struct{}, len(excludedPaths))
			for _, excludedPath := range excludedPaths {
				excludedPathSet[excludedPath] = struct{}{}
			}
			insideExcludedFolder := false
			for _, folder := range relativeParentPaths(relativePath) {
				_, folderExcluded := excludedPathSet[folder]
				if insideExcludedFolder && !folderExcluded {
					continue
				}
				if _, emitted := emittedFolders[folder]; !emitted {
					if err := output.json(listPathEvent{Type: "list", Folder: folder}); err != nil {
						return scanResult{}, fmt.Errorf("write listed folder: %w", err)
					}
					emittedFolders[folder] = struct{}{}
				}
				if folderExcluded {
					if _, emitted := emittedPathExclusions[folder]; !emitted {
						if err := output.json(excludedPathEvent{Type: "excluded", File: folder}); err != nil {
							return scanResult{}, fmt.Errorf("write excluded folder: %w", err)
						}
						emittedPathExclusions[folder] = struct{}{}
					}
					insideExcludedFolder = true
				}
			}
			if _, fileExcluded := excludedPathSet[relativePath]; fileExcluded {
				if err := output.json(listPathEvent{Type: "list", File: relativePath}); err != nil {
					return scanResult{}, fmt.Errorf("write listed file: %w", err)
				}
				if _, emitted := emittedPathExclusions[relativePath]; !emitted {
					if err := output.json(excludedPathEvent{Type: "excluded", File: relativePath}); err != nil {
						return scanResult{}, fmt.Errorf("write excluded file: %w", err)
					}
					emittedPathExclusions[relativePath] = struct{}{}
				}
			}
			if len(excludedPaths) > 0 {
				continue
			}
			if err := output.json(listPathEvent{Type: "list", File: relativePath}); err != nil {
				return scanResult{}, fmt.Errorf("write listed file: %w", err)
			}
		}
		if len(excludedPaths) > 0 {
			if mode == modeJSON {
				for _, excludedPath := range excludedPaths {
					if _, emitted := emittedPathExclusions[excludedPath]; emitted {
						continue
					}
					if err := output.json(excludedPathEvent{Type: "excluded", File: excludedPath}); err != nil {
						return scanResult{}, fmt.Errorf("write excluded path: %w", err)
					}
					emittedPathExclusions[excludedPath] = struct{}{}
				}
			}
			continue
		}
		blocks := target.blocks
		if target.filePath != "" {
			content, err := os.ReadFile(target.filePath)
			if err != nil {
				if writeErr := errors.text("Cannot read file %q: %v", target.filePath, err); writeErr != nil {
					return scanResult{}, fmt.Errorf("write file-read warning: %w", writeErr)
				}
				continue
			}
			blocks = []scanBlock{{firstLine: 1, content: content}}
		}
		scannedCount++
		extension := strings.ToLower(strings.TrimPrefix(filepath.Ext(relativePath), "."))
		findingCounts := make(map[string]int)

		for _, block := range blocks {
			content := block.content
			for _, currentSignature := range loaded.signatures {
				if _, excluded := currentSignature.excludedExtensions[extension]; excluded {
					continue
				}
				if findingCounts[currentSignature.key] >= maxFindingsPerSignaturePerFile {
					continue
				}
				matchLimit := maxFindingsPerSignaturePerFile - findingCounts[currentSignature.key]
				if mode == modeQuick {
					matchLimit = 1
				}
				lineCursor := 0
				line := block.firstLine
				findMatches := currentSignature.expression.FindAllIndex
				if currentSignature.valueGroup > 0 {
					findMatches = currentSignature.expression.FindAllSubmatchIndex
				}
				matches := findMatches(content, matchLimit)
				for matchIndex := 0; ; matchIndex++ {
					if matchIndex == len(matches) {
						if len(matches) < matchLimit {
							break
						}
						// Keep the original input so anchors and word boundaries retain their meaning.
						// Grow only when earlier matches were suppressed.
						matchLimit *= 2
						matches = findMatches(content, matchLimit)
						if matchIndex == len(matches) {
							break
						}
					}
					match := matches[matchIndex]
					valueStart, valueEnd := match[0], match[1]
					if index := 2 * currentSignature.valueGroup; index > 0 && match[index] >= 0 && match[index] < match[index+1] {
						valueStart, valueEnd = match[index], match[index+1]
					}
					lineCursor, line = lineAt(content, valueStart, lineCursor, line, target.filePath != "")
					exact := string(content[valueStart:valueEnd])
					// Older grand reports may hash the full match, including its delimiters.
					if exclusions.excludesMatch(relativePath, exact) ||
						((valueStart != match[0] || valueEnd != match[1]) &&
							exclusions.excludesMatch(relativePath, string(content[match[0]:match[1]]))) {
						if mode == modeJSON {
							if err := output.json(finding{
								Type:  "excluded",
								Key:   currentSignature.key,
								Found: exact,
								Line:  line,
								File:  relativePath,
							}); err != nil {
								return scanResult{}, fmt.Errorf("write excluded finding: %w", err)
							}
						}
						continue
					}
					if loaded.isAllowed(exact) {
						if mode == modeJSON {
							if err := output.json(finding{
								Type:  "allowed",
								Key:   currentSignature.key,
								Found: exact,
								Line:  line,
								File:  relativePath,
							}); err != nil {
								return scanResult{}, fmt.Errorf("write allowed finding: %w", err)
							}
						}
						continue
					}
					foundAny = true
					findingCounts[currentSignature.key]++
					event := newFinding(currentSignature.key, exact, line, relativePath)
					if mode == modeQuick {
						if err := output.json(event); err != nil {
							return scanResult{}, fmt.Errorf("write quick finding: %w", err)
						}
						if printDetails {
							commands, err := formatExcludeCommands(root, event)
							if err != nil {
								return scanResult{}, fmt.Errorf("format quick exclusion commands: %w", err)
							}
							for _, command := range commands {
								if err := output.text("%s: %s", command.Label, command.Command); err != nil {
									return scanResult{}, fmt.Errorf(
										"write %s quick exclusion command: %w",
										command.Label,
										err,
									)
								}
							}
						} else if err := output.text(
							"To print exclusion commands, run cfcli with --mode=quick --print=details.",
						); err != nil {
							return scanResult{}, fmt.Errorf("write quick exclusion hint: %w", err)
						}
						return scanResult{found: true, scannedCount: scannedCount}, nil
					}
					if err := output.json(event); err != nil {
						return scanResult{}, fmt.Errorf("write JSON finding: %w", err)
					}
					if findingCounts[currentSignature.key] == maxFindingsPerSignaturePerFile {
						break
					}
				}
			}
		}
	}

	return scanResult{found: foundAny, scannedCount: scannedCount}, nil
}

func newFinding(key, exact string, line int, relativePath string) finding {
	return finding{
		Type:  "found",
		Key:   key,
		Found: exact,
		Line:  line,
		File:  relativePath,
	}
}

// lineAt advances from cursor to offset over content and reports the 1-based
// number of the line holding offset. Git patch coordinates count LF and CRLF.
// Standalone file scans also count lone CR.
//
// Start with cursor 0 and the first source line of content. Pass the returned
// cursor and line to the next call on the same content with a later offset.
func lineAt(content []byte, offset, cursor, line int, countLoneCR bool) (int, int) {
	for cursor < offset {
		switch content[cursor] {
		case '\r':
			if countLoneCR && (cursor+1 == len(content) || content[cursor+1] != '\n') {
				line++
			}
		case '\n':
			line++
		}
		cursor++
	}
	return cursor, line
}

// relativeParentPaths returns the ancestor folders of a slash-separated relative
// path, outermost first, excluding both the scan root and the path itself. A path
// directly under the root yields an empty slice.
func relativeParentPaths(relativePath string) []string {
	parents := make([]string, 0)
	for parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(relativePath))); parent != "." && parent != ""; parent = filepath.ToSlash(filepath.Dir(filepath.FromSlash(parent))) {
		parents = append(parents, parent)
	}
	for left, right := 0, len(parents)-1; left < right; left, right = left+1, right-1 {
		parents[left], parents[right] = parents[right], parents[left]
	}
	return parents
}
