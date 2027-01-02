// Command khodam runs the harness server and, as a client of that server,
// lets a session create and move items and start or stop workers.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/endymuhardin/khodam/internal/runner"
)

const usage = `usage:
  khodam serve -listen 127.0.0.1:PORT -workspace DIR -data DIR -uploads DIR -uploads-keep DURATION -usage FILE -usage-probe DURATION|off -coordinator-repo REPO -coordinator-instructions FILE -coordinator-context FILE -rules FILE
  khodam -url http://127.0.0.1:PORT board
  khodam -url URL item show ID
  khodam -url URL item create -title T -value V [-weight heavy|light] [-kind item|system] -state active|waiting|parked
                             [-repo R -task T] [-due YYYY-MM-DD -hardness hard|soft] [-system ID] [-waiting-on WHO]
                             [-instruction TEXT] [-reason TEXT] [-draft]
  khodam -url URL item edit ID [-title T] [-weight heavy|light] [-value V] [-due YYYY-MM-DD] [-hardness hard|soft]
                              [-no-due] [-earliest YYYY-MM] [-length weeks|months|long] [-no-plan] [-confirmed] [-reason TEXT]
                              (changes only what is given; -confirmed removes the draft mark; -earliest and -length place it in the plan)
  khodam -url URL item activate ID [-reason TEXT]
  khodam -url URL item park ID [-reason TEXT]
  khodam -url URL item wait ID -on WHO
  khodam -url URL item close ID -outcome TEXT
  khodam -url URL item note ID -text TEXT
  khodam -url URL item start ID -instruction TEXT [-reason TEXT]
                              (activates a parked or waiting item first; the result carries the worker, with its id and "running")
  khodam -url URL item send ID -instruction TEXT    (hands it to the item's running worker as its next turn)
  khodam -url URL item sent ID -text TEXT           (logs an instruction already delivered by a session message)
  khodam -url URL session stop ID
  khodam -url URL undo HASH
  khodam -url URL usage refresh    (gives the usage probe a turn now and prints the plan usage it reports)
  khodam statusline -out FILE    (status line command of started sessions: records the plan usage it is given)
  khodam coordinator-context -file FILE    (hook of the coordinator's session: prints what the server wrote to FILE at its start)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "serve" {
		err = serve(os.Args[2:])
	} else if os.Args[1] == "statusline" {
		err = statusLine(os.Args[2:])
	} else if os.Args[1] == "coordinator-context" {
		err = coordinatorContext(os.Args[2:])
	} else {
		err = client(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "khodam:", err)
		os.Exit(1)
	}
}

// statusLine is run by Claude Code as a session's status line command.
func statusLine(args []string) error {
	fs := flag.NewFlagSet("statusline", flag.ContinueOnError)
	out := fs.String("out", "", "file to write the plan usage to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-out is required")
	}
	text, err := runner.RecordUsage(os.Stdin, *out, time.Now())
	if err != nil {
		return err
	}
	fmt.Println(text)
	return nil
}

// coordinatorContext is run by Claude Code in the coordinator's session when
// its conversation has been cleared or compacted. What it prints is added to
// the new conversation. A file that cannot be read is reported the same way
// and with a zero exit status: the runner passes on the output of a hook
// that succeeded, and the session has to see the error.
func coordinatorContext(args []string) error {
	fs := flag.NewFlagSet("coordinator-context", flag.ContinueOnError)
	file := fs.String("file", "", "file the server wrote at its start (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("-file is required")
	}
	text, err := runner.Context(*file)
	if err != nil {
		text = runner.ContextUnknown(err)
	}
	fmt.Println(text)
	return nil
}
