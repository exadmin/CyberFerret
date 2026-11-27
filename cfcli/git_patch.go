package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const additionsPatchName = "diff-no-removed-lines.patch"

var addedHunkHeader = regexp.MustCompile(`^@@ -[0-9]+,0 \+([0-9]+)(?:,([0-9]+))? @@(?: |$)`)

func readGitPatch(path string) ([]scanTarget, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseGitPatch(content)
}

// parseGitPatch keeps each additions-only hunk separate and uses destination
// paths and line numbers from the patch. Git headers never reach the matcher.
func parseGitPatch(patch []byte) ([]scanTarget, error) {
	var targets []scanTarget
	var target *scanTarget
	var block *scanBlock
	var destination string
	inFile := false
	remaining := 0
	for patchLine := 1; len(patch) > 0; patchLine++ {
		line, rest, _ := bytes.Cut(patch, []byte{'\n'})
		patch = rest
		if remaining > 0 {
			if len(line) == 0 || line[0] != '+' {
				return nil, fmt.Errorf("expected an added line at patch line %d", patchLine)
			}
			block.content = append(block.content, line[1:]...)
			block.content = append(block.content, '\n')
			remaining--
			continue
		}

		header := string(line)
		switch {
		case strings.HasPrefix(header, "diff --git "):
			inFile = true
			target, block, destination = nil, nil, ""
		case strings.HasPrefix(header, "+++ ") && inFile && destination == "":
			var err error
			destination, err = gitPatchDestination(header[len("+++ "):])
			if err != nil {
				return nil, fmt.Errorf("patch line %d: %w", patchLine, err)
			}
		case strings.HasPrefix(header, "@@ "):
			if !inFile || destination == "" || destination == "/dev/null" {
				return nil, fmt.Errorf("hunk at patch line %d has no destination file", patchLine)
			}
			firstLine, count, err := addedHunkRange(header)
			if err != nil {
				return nil, fmt.Errorf("patch line %d: %w", patchLine, err)
			}
			if target == nil {
				targets = append(targets, scanTarget{relativePath: destination})
				target = &targets[len(targets)-1]
			}
			target.blocks = append(target.blocks, scanBlock{firstLine: firstLine})
			block = &target.blocks[len(target.blocks)-1]
			remaining = count
		case header == `\ No newline at end of file` && block != nil && bytes.HasSuffix(block.content, []byte{'\n'}):
			block.content = block.content[:len(block.content)-1]
		case header == "":
		case !inFile || block != nil || line[0] == '+':
			return nil, fmt.Errorf("unexpected content at patch line %d", patchLine)
		}
	}
	if remaining > 0 {
		return nil, fmt.Errorf("patch ended with %d added lines left in the hunk", remaining)
	}
	return targets, nil
}

func addedHunkRange(header string) (int, int, error) {
	match := addedHunkHeader.FindStringSubmatch(header)
	if match == nil {
		return 0, 0, fmt.Errorf("expected an additions-only hunk header")
	}
	firstLine, startErr := strconv.Atoi(match[1])
	count := 1
	var countErr error
	if match[2] != "" {
		count, countErr = strconv.Atoi(match[2])
	}
	if startErr != nil || countErr != nil || firstLine < 1 || count < 1 || count-1 > math.MaxInt-firstLine {
		return 0, 0, fmt.Errorf("invalid destination range in hunk header")
	}
	return firstLine, count, nil
}

func gitPatchDestination(value string) (string, error) {
	// Git separates an unquoted path containing spaces from the end of the header with a tab.
	value = strings.TrimSuffix(value, "\t")
	if strings.HasPrefix(value, "\"") {
		decoded, err := strconv.Unquote(value)
		if err != nil {
			return "", fmt.Errorf("invalid quoted destination path: %w", err)
		}
		value = decoded
	}
	if value == "/dev/null" {
		return value, nil
	}
	path, ok := strings.CutPrefix(value, "b/")
	if !ok {
		return "", fmt.Errorf("destination path must have the Git b/ prefix")
	}
	if err := validateRelativeGitPath(path); err != nil {
		return "", fmt.Errorf("invalid destination path %q: %w", path, err)
	}
	return path, nil
}
