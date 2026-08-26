package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/gurpreetsingh/jt-protocol-server/internal/sms"
)

// runSMSGateway renders SMS commands without sending them.
//
// SMS is the out-of-band path: it is how a device that has lost its data
// session, or been pointed at the wrong server, is recovered. The library
// behind it is complete, but no carrier has been chosen, so there is no
// transport to send through and this command refuses to pretend otherwise.
//
// Rendering alone is still worth having. Every ODM invents its own command
// syntax, the profiles here are transcribed from requirement documents and
// verified against no hardware at all, and the cost of discovering a wrong
// template is a bricked device in a truck. Printing the exact bytes lets a
// template be checked against a vendor's documentation before anyone relies
// on it.
func runSMSGateway(args []string) error {
	fs := flag.NewFlagSet("smsgw", flag.ExitOnError)
	command := fs.String("command", "", "command to render; see -list")
	msisdn := fs.String("msisdn", "", "destination number, for the preview only")
	list := fs.Bool("list", false, "list the command set and each command's arguments")
	confirm := fs.Bool("confirm", false, "acknowledge a destructive command")

	var kv argList
	fs.Var(&kv, "arg", "template argument as key=value; repeatable")
	if err := fs.Parse(args); err != nil {
		return err
	}

	profile := sms.GenericProfile()

	if *list || *command == "" {
		printSMSCommands(profile)
		if *command == "" && !*list {
			return errors.New("smsgw: no -command given")
		}
		return nil
	}

	cmd := sms.Command(*command)
	text, err := profile.Render(cmd, kv.m)
	if err != nil {
		return err
	}

	// The same gate the API and the console apply, for the same reason: an SMS
	// cannot be acknowledged, so it cannot be safely retried and cannot be
	// taken back.
	if cmd.Destructive() && !*confirm {
		fmt.Fprintf(os.Stderr, "smsgw: %s is destructive and would send: %s\n", cmd, text)
		return fmt.Errorf("%w: pass -confirm", sms.ErrConfirmationRequired)
	}

	fmt.Printf("profile      %s\n", profile.Name)
	fmt.Printf("command      %s%s\n", cmd, destructiveNote(cmd))
	if *msisdn != "" {
		fmt.Printf("to           %s\n", *msisdn)
	}
	fmt.Printf("text         %s\n", text)
	fmt.Printf("bytes        % x\n", text)

	fmt.Fprintln(os.Stderr,
		"\nsmsgw: nothing was sent. No carrier transport is configured, and the\n"+
			"profile above is transcribed from a requirement document rather than\n"+
			"confirmed against hardware. Verify it with the vendor before use.")
	return nil
}

func destructiveNote(c sms.Command) string {
	if c.Destructive() {
		return "  (destructive)"
	}
	return ""
}

func printSMSCommands(p sms.Profile) {
	cmds := make([]string, 0, len(p.Templates))
	for c := range p.Templates {
		cmds = append(cmds, string(c))
	}
	sort.Strings(cmds)

	fmt.Fprintf(os.Stderr, "profile %s — unverified against hardware\n\n", p.Name)
	for _, name := range cmds {
		c := sms.Command(name)
		tpl := p.Templates[c]
		fmt.Fprintf(os.Stderr, "  %-22s %-18s", name, tpl.Text)
		if len(tpl.Args) > 0 {
			fmt.Fprintf(os.Stderr, " -arg %s", strings.Join(tpl.Args, "= -arg ")+"=")
		}
		fmt.Fprint(os.Stderr, destructiveNote(c), "\n")
	}
}

// argList collects repeated -arg key=value flags.
type argList struct{ m map[string]string }

func (a *argList) String() string { return fmt.Sprint(a.m) }

func (a *argList) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok {
		return fmt.Errorf("smsgw: argument %q is not key=value", v)
	}
	if a.m == nil {
		a.m = map[string]string{}
	}
	a.m[k] = val
	return nil
}
