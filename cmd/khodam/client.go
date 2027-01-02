package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type api struct{ base string }

// call sends a request to the server. The Origin header is the server's own
// address: the server accepts state-changing requests from its own origin
// only, which keeps other web pages in a browser from sending them.
func (a api) call(method, path string, body any) ([]byte, error) {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, a.base+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Origin", a.base)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusConflict {
		var need struct {
			ReasonRequired string `json:"reasonRequired"`
		}
		if json.Unmarshal(out, &need) == nil && need.ReasonRequired != "" {
			return nil, fmt.Errorf("a reason is required (pass -reason): %s", need.ReasonRequired)
		}
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func printJSON(data []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return err
	}
	fmt.Println(buf.String())
	return nil
}

func client(args []string) error {
	global := flag.NewFlagSet("khodam", flag.ContinueOnError)
	base := global.String("url", "", "address of the running server, e.g. http://127.0.0.1:7070 (required)")
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	if err := global.Parse(args); err != nil {
		return err
	}
	if *base == "" {
		return errors.New("-url is required")
	}
	if _, err := url.ParseRequestURI(*base); err != nil {
		return fmt.Errorf("invalid -url %q", *base)
	}
	a := api{base: strings.TrimRight(*base, "/")}
	rest := global.Args()
	if len(rest) == 0 {
		return errors.New("a command is required\n" + usage)
	}

	switch rest[0] {
	case "board":
		out, err := a.call("GET", "/api/board", nil)
		if err != nil {
			return err
		}
		return printJSON(out)
	case "undo":
		if len(rest) != 2 {
			return errors.New("usage: undo HASH")
		}
		_, err := a.call("POST", "/api/filed/"+url.PathEscape(rest[1])+"/undo", nil)
		return err
	case "usage":
		if len(rest) != 2 || rest[1] != "refresh" {
			return errors.New("usage: usage refresh")
		}
		out, err := a.call("POST", "/api/usage/refresh", nil)
		if err != nil {
			return err
		}
		return printJSON(out)
	case "session":
		if len(rest) != 3 || rest[1] != "stop" {
			return errors.New("usage: session stop ID")
		}
		_, err := a.call("POST", "/api/sessions/"+url.PathEscape(rest[2])+"/stop", nil)
		return err
	case "item":
		return item(a, rest[1:])
	}
	return fmt.Errorf("unknown command %q\n%s", rest[0], usage)
}

func item(a api, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: item show|create|edit|activate|park|wait|close|note|start|send|sent ...")
	}
	verb := args[0]
	fs := flag.NewFlagSet("item "+verb, flag.ContinueOnError)
	if verb == "create" {
		n := map[string]*string{}
		for _, f := range []string{"title", "kind", "state", "weight", "value", "repo", "task", "due", "hardness", "system", "waiting-on", "instruction", "reason"} {
			n[f] = fs.String(f, "", "")
		}
		draft := fs.Bool("draft", false, "mark the item as a draft to be confirmed")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *n["kind"] == "" {
			return errors.New("-kind is required: item or system")
		}
		body := map[string]any{"title": *n["title"], "kind": *n["kind"], "state": *n["state"], "weight": *n["weight"],
			"value": *n["value"], "repo": *n["repo"], "task": *n["task"], "dueDate": *n["due"], "dueHardness": *n["hardness"],
			"system": *n["system"], "waitingOn": *n["waiting-on"], "instruction": *n["instruction"], "reason": *n["reason"], "draft": *draft}
		out, err := a.call("POST", "/api/items", body)
		if err != nil {
			return err
		}
		return printJSON(out)
	}
	if len(args) < 2 {
		return fmt.Errorf("usage: item %s ID ...", verb)
	}
	id := args[1]
	if verb == "show" {
		out, err := a.call("GET", "/api/items/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		return printJSON(out)
	}
	if verb == "edit" {
		// Only the flags that are given are sent; the rest of the item stays.
		names := map[string]string{"title": "title", "weight": "weight", "value": "value", "due": "dueDate", "hardness": "dueHardness", "reason": "reason",
			"earliest": "planEarliest", "length": "planLength"}
		for name := range names {
			fs.String(name, "", "")
		}
		fs.Bool("no-due", false, "remove the due date")
		fs.Bool("no-plan", false, "take the item out of the plan")
		fs.Bool("confirmed", false, "remove the draft mark")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("item edit: unexpected argument %q", fs.Arg(0))
		}
		body := map[string]any{}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "no-due":
				body["clearDue"] = f.Value.String() == "true"
			case "no-plan":
				body["clearPlan"] = f.Value.String() == "true"
			case "confirmed":
				body["confirmed"] = f.Value.String() == "true"
			default:
				body[names[f.Name]] = f.Value.String()
			}
		})
		out, err := a.call("POST", "/api/items/"+url.PathEscape(id)+"/edit", body)
		if err != nil {
			return err
		}
		return printJSON(out)
	}
	fields := map[string]string{"activate": "reason", "park": "reason", "wait": "on", "close": "outcome", "note": "text", "start": "instruction", "send": "instruction", "sent": "text"}
	field, ok := fields[verb]
	if !ok {
		return fmt.Errorf("unknown item command %q", verb)
	}
	value := fs.String(field, "", "")
	body := map[string]string{}
	if verb == "start" {
		// Starting the worker of a parked or waiting item activates it.
		fs.StringVar(new(string), "reason", "", "")
	}
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	body[field] = *value
	if f := fs.Lookup("reason"); f != nil {
		body["reason"] = f.Value.String()
	}
	out, err := a.call("POST", "/api/items/"+url.PathEscape(id)+"/"+verb, body)
	if err != nil {
		return err
	}
	return printJSON(out)
}
