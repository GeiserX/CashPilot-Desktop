// Command cpbackup opens a CashPilot backup (.cpbackup) on your own machine.
//
// Run it from a checkout of the release that made the backup. Put the backup in
// the folder where you run git clone; after cd it is one level up:
//
//	git clone --branch <version> https://github.com/GeiserX/CashPilot-Desktop cashpilot-src
//	cd cashpilot-src
//	go run ./cmd/cpbackup decrypt ../worker.cpbackup --out restored
//	go run ./cmd/cpbackup keygen
//
// Do not "go run" the module at @latest or at a tag: the module path has no /v2
// suffix, so Go resolves @latest to v1.7.0 and refuses every v2 tag.
//
// decrypt writes one tar per backed-up folder into DIR, which you then extract into
// an empty volume before the service first starts (docs/backup.md). It opens files
// from CashPilot Desktop and from the CashPilot web app alike.
//
// The passphrase or private key is read from the terminal without echo (or from
// stdin when piped), never from the command line, where it would land in shell
// history and the process list.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/statebackup"
	"golang.org/x/term"
)

var errArchivePermissions = errors.New("could not verify private archive permissions")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, readSecret, createArchive))
}

// readSecret reads one line without echo from a terminal, or plainly from a pipe.
func readSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

const usageLine = "usage: cpbackup decrypt FILE --out DIR | cpbackup keygen | cpbackup help"

const helpText = usageLine + `

cpbackup opens a CashPilotClub backup (.cpbackup) on your own machine.

Commands:
  decrypt FILE --out DIR   check and open FILE, and write one tar per backed-up
                           folder into DIR
  keygen                   make a key pair for public-key backups
  help                     show this help (also -h, --help)

Flags for decrypt:
  --out DIR   folder for the tar files; created if missing, and it must not
              already hold an archive of the same name

The passphrase or private key is asked for at the prompt (read from stdin when
piped), never taken from the command line.

Example:
Run it from a checkout of the release that made the backup, and replace
<version> with that release's tag, such as v2.3.0. Put worker.cpbackup in the
folder where you run git clone. After cd it is one level up, so the decrypt
line names it ../worker.cpbackup:
  git clone --branch <version> https://github.com/GeiserX/CashPilot-Desktop cashpilot-src
  cd cashpilot-src
  go run ./cmd/cpbackup decrypt ../worker.cpbackup --out restored

Restore steps: docs/backup.md
(https://github.com/GeiserX/CashPilot-Desktop/blob/main/docs/backup.md)
`

// usageError says what is wrong with the command line, then how to call it.
func usageError(stderr io.Writer, format string, a ...any) int {
	fmt.Fprintf(stderr, "error: "+format+"\n", a...)
	fmt.Fprintln(stderr, usageLine)
	fmt.Fprintln(stderr, "Run \"cpbackup help\" for the full help.")
	return 2
}

func run(args []string, stdout, stderr io.Writer, secret func(string) (string, error), create func(string) (*os.File, error)) (exitCode int) {
	if len(args) == 0 {
		fmt.Fprint(stderr, helpText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, helpText)
		return 0
	case "keygen":
		// Settle the command line before making a key, so a typo never prints one:
		// no arguments makes a key, exactly one -h or --help prints the help, and
		// anything else (including "--" and "--help=x") is a usage error.
		switch rest := args[1:]; {
		case len(rest) == 1 && (rest[0] == "-h" || rest[0] == "--help"):
			fmt.Fprint(stdout, helpText)
			return 0
		case len(rest) > 0:
			return usageError(stderr, "keygen takes no arguments, got %q", rest[0])
		}
		priv, pub, err := statebackup.GenerateKeypair()
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "private key (keep this, offline; it opens your backups): %s\n", priv)
		fmt.Fprintf(stdout, "public key (paste this into CashPilotClub): %s\n", pub)
		return 0
	case "decrypt":
	default:
		return usageError(stderr, "unknown command %q", args[0])
	}

	fs := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	// Parse errors and -h are reported below, in the same words as the others.
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "folder to write the tar files into (created if missing)")
	// Let the file come before or after --out.
	var file string
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		file, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, helpText)
			return 0
		}
		return usageError(stderr, "%v", err)
	}
	extra := fs.Args()
	if file == "" && len(extra) > 0 {
		file, extra = extra[0], extra[1:]
	}
	switch {
	case len(extra) > 0:
		return usageError(stderr, "unexpected argument %q", extra[0])
	case file == "":
		return usageError(stderr, "decrypt needs the backup FILE")
	case *out == "":
		return usageError(stderr, "--out is required: name the folder for the tar files")
	}

	bundle, err := statebackup.ReadBundleFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	header, err := statebackup.ReadHeader(bundle)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var payload []byte
	if header.Mode == statebackup.ModePassphrase {
		s, rerr := secret("Passphrase: ")
		if rerr != nil {
			fmt.Fprintln(stderr, "error:", rerr)
			return 1
		}
		payload, err = statebackup.Open(bundle, s, "")
	} else {
		s, rerr := secret("Private key (hex): ")
		if rerr != nil {
			fmt.Fprintln(stderr, "error:", rerr)
			return 1
		}
		payload, err = statebackup.Open(bundle, "", strings.TrimSpace(s))
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	archives, err := statebackup.SplitArchives(payload)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	targets := map[string]string{}
	if list, ok := header.Metadata["targets"].([]any); ok {
		for _, t := range list {
			if s, ok := t.(string); ok {
				trimmed := strings.TrimRight(s, "/")
				targets[trimmed[strings.LastIndex(trimmed, "/")+1:]] = s
			}
		}
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	names := make([]string, 0, len(archives))
	for name := range archives {
		names = append(names, name)
	}
	sort.Strings(names)
	written := make([]string, 0, len(names))
	defer func() {
		if exitCode == 0 {
			return
		}
		for _, path := range written {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(stderr, "error: could not clean up %s: %v\n", path, err)
			}
		}
	}()
	for _, name := range names {
		path := filepath.Join(*out, name+".tar")
		// Create a private file without overwriting an earlier restore.
		f, err := create(path)
		if err != nil {
			if errors.Is(err, errArchivePermissions) {
				fmt.Fprintf(stderr, "error: %v. Choose an --out folder on a drive that supports Windows permissions.\n", err)
			} else {
				fmt.Fprintf(stderr, "error: %s already exists or cannot be written (%v). Use an empty --out folder.\n", path, err)
			}
			return 1
		}
		written = append(written, path)
		_, werr := f.Write(archives[name])
		cerr := f.Close()
		if werr != nil || cerr != nil {
			fmt.Fprintf(stderr, "error: could not write %s\n", path)
			return 1
		}
	}
	fmt.Fprintf(stdout, "%v from %v, checksum verified.\n", orUnknown(header.Metadata["slug"]), orUnknown(header.Metadata["worker"]))
	for _, name := range names {
		where := targets[name]
		if where == "" {
			where = "/" + name
		}
		fmt.Fprintf(stdout, "  %s  ->  restores %s\n", filepath.Join(*out, name+".tar"), where)
	}
	return 0
}

func orUnknown(v any) any {
	if v == nil || v == "" {
		return "?"
	}
	return v
}
