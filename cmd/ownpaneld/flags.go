package main

import (
	"flag"
	"log/slog"
	"strings"
)

// listFlag collects a flag that may be given several times.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// retiredMailFlags defines flags of versions with e-mail, which moved to
// OwnMail, so service arguments and scripts that still pass them keep
// working. bools are flags without a value (-no-mail). The flags are
// ignored; warnRetiredFlags logs the ones that were set.
func retiredMailFlags(fs *flag.FlagSet, values []string, bools []string) {
	for _, name := range values {
		fs.String(name, "", "ignored: e-mail moved to OwnMail")
	}
	for _, name := range bools {
		fs.Bool(name, false, "ignored: e-mail moved to OwnMail")
	}
}

// warnRetiredFlags logs once for each flag of retiredMailFlags that was
// set (call it after fs.Parse).
func warnRetiredFlags(fs *flag.FlagSet) {
	fs.Visit(func(f *flag.Flag) {
		if f.Usage == "ignored: e-mail moved to OwnMail" {
			slog.Warn("e-mail moved to OwnMail; the flag is ignored", "flag", "-"+f.Name)
		}
	})
}
