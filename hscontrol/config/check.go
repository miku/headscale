package config

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/juanfont/headscale/hscontrol/types"
)

// ErrCheckFailed is a check of "headscale check all" with a line that is
// FAIL.
var ErrCheckFailed = errors.New("check failed")

// CheckConfig loads the configuration as serve does, from path, or found
// in the places serve searches when path is "", and validates it. The
// result is never nil: its Config is set once loading succeeded, also when
// validation fails, and its Warnings hold what loading and validation warn
// about.
func CheckConfig(path string, environ []string) (*Loaded, error) {
	l, err := Load(path, path != "", environ)

	switch {
	case err != nil && path != "":
		return l, fmt.Errorf("loading config file %s: %w", path, err)
	case err != nil:
		return l, fmt.Errorf("loading config: %w", err)
	}

	err = Validate(l.Config)
	l.Warnings = append(l.Warnings, Warnings(l.Config)...)

	return l, err
}

// Source names where l came from: its file, or the defaults and the
// environment.
func (l *Loaded) Source() string {
	return cmp.Or(l.File, "(defaults and environment)")
}

// CheckAll writes the report of "headscale check all" to w: the
// configuration from src, which failed with err or is cfg, then each file
// it names, with ok, FAIL (the error below it) or skip. Skip is a key file
// that startup creates when it is missing, or a "file:<path>" secret. It
// returns ErrCheckFailed when any line is FAIL.
func CheckAll(w io.Writer, cfg *types.Config, src string, err error) error {
	if err != nil {
		printCheckLine(w, "FAIL", "config", src, len("config"), err)

		return fmt.Errorf("%w: config, files not checked", ErrCheckFailed)
	}

	files := Files(cfg)

	width := len("config")
	for _, f := range files {
		width = max(width, len(f.Key))
	}

	printCheckLine(w, "ok", "config", src, width, nil)

	failed := 0

	for _, f := range files {
		err := f.Check()

		switch {
		case err == nil:
			printCheckLine(w, "ok", f.Key, f.Path, width, nil)
		case f.CreatedAtStartup && errors.Is(err, os.ErrNotExist):
			printCheckLine(w, "skip", f.Key, f.Path+" (missing; startup creates it)", width, nil)
		case errors.Is(err, ErrSecretNotRead):
			printCheckLine(w, "skip", f.Key, f.Path+" ("+err.Error()+")", width, nil)
		default:
			failed++

			printCheckLine(w, "FAIL", f.Key, f.Path, width, err)
		}
	}

	if failed > 0 {
		return fmt.Errorf("%w: %d of %d files", ErrCheckFailed, failed, len(files))
	}

	return nil
}

// printCheckLine prints one result; an error goes indented below it.
func printCheckLine(w io.Writer, status, key, path string, width int, err error) {
	fmt.Fprintf(w, "%-4s  %-*s  %s\n", status, width, key, path)

	if err != nil {
		for l := range strings.SplitSeq(err.Error(), "\n") {
			fmt.Fprintf(w, "      %s\n", l)
		}
	}
}
