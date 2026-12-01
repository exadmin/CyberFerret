# CyberFerret Go scanner

The Go CLI refreshes and decrypts the CyberFerret dictionary, then scans files selected by Git. It includes tracked
files and untracked files that standard Git ignore rules do not exclude.

## Prerequisites

- Go 1.21 or newer to build the command.
- Git available on `PATH` at runtime.
- `CYBER_FERRET_PASSWORD` set to the dictionary decryption password.

## Build

Run this command from `cfcli`:

```shell
go build -o cfcli .
```

On Windows, the output file is `cfcli.exe`.

## Usage

Print the application version and exit without scanning:

```shell
./cfcli --version
```

This command does not require Git, a dictionary, or `CYBER_FERRET_PASSWORD`. It prints the version even when
`CYBER_FERRET_SILENT_MODE=true`.

Scan every selected file in the default JSON mode:

```shell
./cfcli /path/to/repository
```

Stop after the first non-allowed finding:

```shell
./cfcli --mode=quick /path/to/repository
```

Print copy-ready exclusion commands after the first non-allowed finding:

```shell
./cfcli --mode=quick --print=details /path/to/repository
```

Restrict either mode to a staged-file list:

```shell
./cfcli --mode=json /path/to/repository /path/to/staged-files.txt
```

Scan the additions-only Git patch produced by the commit hook:

```shell
./cfcli --mode=quick /path/to/repository /path/to/diff-no-removed-lines.patch
```

The filename `diff-no-removed-lines.patch` identifies the patch when you pass it as the second positional
argument. The scanner reads the destination path from the file header and the line range from the hunk header.
Findings and file exclusions use the staged file paths.

Report each folder and file immediately before the scanner processes it:

```shell
./cfcli --verbose=true --mode=json /path/to/repository
```

`--mode`, `--print`, and `--verbose` are optional, may appear in any order, and must precede `FOLDER_PATH`.
`--print=details` applies only to quick mode. In other modes, the scanner prints a warning and ignores it. Verbose
defaults to `false` and accepts only `true` or `false`. The optional list contains one Git path per line. Each path is
relative to `FOLDER_PATH`. Empty lines and duplicate paths are ignored. Absolute paths and paths that escape
`FOLDER_PATH` are rejected.

## Full scan cache

When you pass only the repository path, `cfcli` saves the result of a successful scan to
`.qubership/cfcli-last-scan.json` in that repository. This applies to both JSON and quick mode. Scans that take a
file list or a Git patch bypass this cache.

A cache hit requires the same Git `HEAD`, dictionary version, CLI version, and effective scan options.
`cfcli` also checks the contents of the selected working-tree files and `.qubership/grand-report.json`, so local
edits, new untracked files, and changed exclusions can invalidate the cache. On a hit, `cfcli` replays the saved
scan output and returns the original exit code without matching signatures again.

The `result` field uses the same AES-256-CBC encryption, initialization vector, PKCS#7 padding, and Base64 encoding
as the dictionary. It uses the same key derived from `CYBER_FERRET_PASSWORD`. The `integrity` field authenticates
the encrypted result and its metadata.

If the cache is missing, the inputs change, or the cached result fails to verify or decrypt, `cfcli` scans again.
After a successful scan, it replaces the cache file atomically.

## Manage exclusions

Use an explicit operation to add or remove an exclusion:

```text
cfcli exclude <add|remove> FOLDER_PATH JSON_OBJECT
```

`add` ensures that the exclusion exists. `remove` ensures that it does not exist. Both operations are idempotent:
repeating an operation succeeds without changing the report. The repository folder must already exist.

The original command remains an alias for adding a `found` exclusion:

```text
cfcli exclude FOLDER_PATH JSON_OBJECT
```

The JSON argument may start with the `JSON:` protocol prefix printed by the scanner.

### Exclude a finding

A `found` target excludes one exact detected value in one file. The required fields are `type`, `found`, and `file`.
Fields such as `key` and `line` may be included when copying the complete scanner event.

```shell
./cfcli exclude add /path/to/repository \
  '{"type":"found","key":"EMAIL","found":"ci.noreply@example.com","line":89,"file":"docs/notifications.md"}'
```

Remove the same exclusion:

```shell
./cfcli exclude remove /path/to/repository \
  '{"type":"found","found":"ci.noreply@example.com","file":"docs/notifications.md"}'
```

For a finding, the report stores `SHA-256(found)` in `t-hash` and `SHA-256(file)` in `f-hash`.

### Exclude a file

A `file` target excludes the complete file:

```shell
./cfcli exclude add /path/to/repository \
  '{"type":"file","file":"src/generated/App.java"}'
```

Remove the file exclusion:

```shell
./cfcli exclude remove /path/to/repository \
  '{"type":"file","file":"src/generated/App.java"}'
```

### Exclude a folder

A `folder` target excludes the complete directory subtree:

```shell
./cfcli exclude add /path/to/repository \
  '{"type":"folder","folder":"src/generated"}'
```

Remove the folder exclusion:

```shell
./cfcli exclude remove /path/to/repository \
  '{"type":"folder","folder":"src/generated"}'
```

File and folder targets store `00000000` in `t-hash`. Their normalized relative path is hashed into `f-hash`.
Backslashes are converted to `/`, and redundant `.` segments are removed. Absolute paths and paths that escape
`FOLDER_PATH` are rejected. The target itself does not need to exist.

All operations preserve unrelated exclusions and sort the report by `f-hash`, then `t-hash`. Changes are written
atomically. The command creates `.qubership/grand-report.json` when an addition requires it. Invalid targets and invalid
existing reports produce an error without changing any file.

Successful operations return exit code `0` and report whether the exclusion was added, removed, already present, or
already absent. Failures return exit code `1`. Exclusion management does not refresh or decrypt the dictionary and does
not require `CYBER_FERRET_PASSWORD`.

Running `cfcli` without arguments or with an incomplete `exclude` command prints help for both scan and exclusion
syntax.

## Dictionary cache

The encrypted cache is `~/.qubership/sensitive-signatures.encrypted`. A missing cache or one older than eight hours
is refreshed from the CyberFerretDictionary repository. Refresh has a 15-second timeout. A failed refresh falls back
to an existing cache.

The decrypted dictionary remains in memory. `VERSION` is reported for diagnostics, and `(exclude-ext)` values skip
signatures for the listed file extensions. An `(allowed)` value without `*` suppresses an exact case-insensitive match.
In an `(allowed)` value with wildcards, each `*` matches one or more nonwhitespace characters. Other characters are
literal, and the pattern must match the complete detected value. For example, `*@example.com` allows
a nonempty, whitespace-free local part at `example.com`. It rejects an empty local part or one containing spaces.

In a `(regexp)` rule, wrap the part to report in a named capture `(?P<value>...)` when the expression also consumes
delimiters. A nonempty `value` capture supplies the reported text and line, and the text used for `allowed` checks and
exclusions. An absent or empty capture uses the full match. Existing exclusions that hash the full match still apply.

## Output

Set `CYBER_FERRET_SILENT_MODE=true` to print only findings, warnings, errors, and quick-mode finding hints or
exclusion commands. A scan without findings or warnings produces no console output. This setting suppresses
informational messages, verbose path events, and allowed or excluded matches without buffering output.
Only the exact value `true` enables silent mode. Other values preserve normal output. Exit codes remain unchanged.
Help and exclusion commands keep their normal output. The FX application sets this variable to `false` for its
scanner subprocess so console logs and UI events remain available even when the parent environment enables silent mode.

Every flushed output line starts with `TEXT: ` or `JSON: `. JSON findings have this shape:

```text
JSON: {"type":"found","key":"SIGNATURE","found":"matched value","line":43,"file":"relative/path.txt"}
```

After a quick-mode finding, the scanner prints a short hint:

```text
TEXT: To print exclusion commands, run cfcli with --mode=quick --print=details.
```

With `--mode=quick --print=details`, three `TEXT:` lines contain the matching `cfcli exclude` command for POSIX
shells, PowerShell, and `cmd.exe`. Copy the command after the label for your shell to add the finding to
`grand-report.json`. The variants are always printed in that order, regardless of the operating system that runs
`cfcli`.

```text
TEXT: POSIX: cfcli exclude '/path/to/repository' 'JSON: {"type":"found",...}'
TEXT: PowerShell: cfcli exclude 'C:\path\to\repository' 'JSON: {"type":"found",...}'
TEXT: cmd.exe: cfcli exclude "C:\path\to\repository" "JSON: {\"type\":\"found\",...}"
```

`cmd.exe` expands text such as `%NAME%` as an environment variable before starting `cfcli`, including inside double
quotes. Use the PowerShell command when a path or finding contains percent-delimited text that could be expanded.

JSON mode also reports dictionary allowed values and applied grand-report exclusions:

```text
JSON: {"type":"allowed","key":"SIGNATURE","found":"matched value","line":43,"file":"relative/path.txt"}
JSON: {"type":"excluded","file":"relative/directory"}
JSON: {"type":"excluded","key":"SIGNATURE","found":"matched value","line":43,"file":"relative/path.txt"}
```

With `--verbose=true`, the command emits parent folders once and each file before processing it:

```text
JSON: {"type":"list","folder":"relative/directory"}
JSON: {"type":"list","file":"relative/directory/file.txt"}
```

The root folder is not emitted. A fully excluded path produces its `list` event followed by its `excluded` event. Files
below a fully excluded directory are not listed, read, scanned, or counted. Verbose list events do not affect the exit
code or scanned-file count.

Each fully excluded file or directory is reported once. Quick mode does not report allowed or excluded signature
matches. With verbose enabled, it does report full path exclusions after their `list` events. Only `found` events count
as findings and cause exit code `2`. If a match is both allowed and excluded, only the `excluded` event is emitted.

`found` contains the complete exact match, and `line` is the one-based number of the line containing the match. JSON
mode does not print the selected paths by default. After the dictionary version, `cfcli` prints
`TEXT: Scanning is in progress. Please wait.` for a new scan or `TEXT: Using the cached scan result.` for a cache hit.
Both print `TEXT: Total files scanned N` and `TEXT: Scanning is finished in S.SSS seconds.` at the end. Silent mode
suppresses these status lines. `N` excludes files skipped after read errors or full grand-report exclusions. In quick
mode, it includes the file with the first finding and excludes files that were not visited after the stop.

Exit codes are:

- `0`: The scan completes without findings, or the `exclude` command succeeds.
- `1`: Arguments, dictionary cache access, password lookup, dictionary decryption, or another runtime operation fails.
- `2`: At least one non-allowed match is found.
- `3`: A dictionary expression is incompatible with Go RE2.

## Ignore behavior

Git determines which files are eligible. The command honors repository `.gitignore` files, `.git/info/exclude`, Git's
configured global excludes file, and `~/.gitignore_global` when that file exists. A tracked file remains eligible even
if a later ignore rule matches it, which is standard Git behavior.

Before scanning, the command also loads `<FOLDER_PATH>/.qubership/grand-report.json` when it exists. Each exclusion
contains a SHA-256 hash of a relative file path in `f-hash` and either a SHA-256 hash of an exact match in `t-hash` or
the special value `00000000`. Relative paths use `/` separators. Exact-match exclusions suppress only that text in that
file. The special value excludes the named file or an entire directory subtree.

Files skipped by a full file or directory exclusion are not included in `Total files scanned`. If the report cannot be
read or parsed, the command prints a `TEXT:` warning with the absolute report path and continues without exclusions.
