// Command khodam runs the harness server and, as a client of that server,
// lets a session create and move items and start or stop workers.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  khodam serve -listen 127.0.0.1:PORT -workspace DIR -data DIR -uploads DIR -uploads-keep DURATION -coordinator-repo REPO
  khodam -url http://127.0.0.1:PORT board
  khodam -url URL item show ID
  khodam -url URL item create -title T -value V [-weight heavy|light] [-kind item|system] -state active|waiting|parked
                             [-repo R -task T] [-due YYYY-MM-DD -hardness hard|soft] [-system ID] [-waiting-on WHO]
                             [-instruction TEXT] [-reason TEXT] [-draft]
  khodam -url URL item edit ID [-title T] [-weight heavy|light] [-value V] [-due YYYY-MM-DD] [-hardness hard|soft]
                              [-no-due] [-confirmed] [-reason TEXT]    (changes only what is given; -confirmed removes the draft mark)
  khodam -url URL item activate ID [-reason TEXT]
  khodam -url URL item park ID [-reason TEXT]
  khodam -url URL item wait ID -on WHO
  khodam -url URL item close ID -outcome TEXT
  khodam -url URL item note ID -text TEXT
  khodam -url URL item start ID -instruction TEXT
  khodam -url URL item send ID -instruction TEXT    (hands it to the item's running worker as its next turn)
  khodam -url URL item sent ID -text TEXT           (logs an instruction already delivered by a session message)
  khodam -url URL session stop ID
  khodam -url URL undo HASH
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "serve" {
		err = serve(os.Args[2:])
	} else {
		err = client(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "khodam:", err)
		os.Exit(1)
	}
}
