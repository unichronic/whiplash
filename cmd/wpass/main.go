// Command wpass is the Mac dev CLI: the same core the app runs, driven from a
// terminal so the core can be built and debugged without a phone. Not shipped.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/unichronic/whiplash/mobile"
)

type cli struct{ paired chan struct{} }

func (c cli) ChatsChanged()          {}
func (c cli) BriefReady(text string) { fmt.Println(text) }
func (c cli) Paired()                { close(c.paired) }
func (c cli) WantStop()              {}
func (c cli) Progress(j string) {
	var p struct{ Done, Total int }
	json.Unmarshal([]byte(j), &p)
	fmt.Fprintf(os.Stderr, "part %d of %d done\n", p.Done, p.Total)
}

const usage = `usage: wpass [-data DIR] <command>

  pair <phone>            link as a device (enter the code in WhatsApp → Linked devices)
  sync                    connect, catch up, list chats
  chats                   list chats with unread counts
  summarize [flags]       -chat ID -unread -since 24h
  ask [flags] "question"  same flags as summarize
  brief                   catch up and write the brief now
  set key=value ...       base_url, model, api_key, context_tokens, brief_at, debug
  debug                   status, runs and recent events (JSON)`

func main() {
	data := flag.String("data", "data", "data directory")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	l := cli{paired: make(chan struct{})}
	if err := mobile.Start(*data, "Local", l); err != nil {
		fail(err)
	}
	defer mobile.Stop()
	args := flag.Args()[1:]

	switch flag.Arg(0) {
	case "pair":
		if len(args) != 1 {
			fail(fmt.Errorf("pair needs a phone number with country code"))
		}
		code, err := mobile.Pair(args[0])
		check(err)
		fmt.Println("On your phone: WhatsApp → Linked devices → Link a device → Link with phone number instead\nCode:", code)
		select {
		case <-l.paired:
			fmt.Println("Linked. Receiving recent history for 60 s…")
			mobile.SetReason("ui", true)
			time.Sleep(60 * time.Second)
			printChats()
		case <-time.After(3 * time.Minute):
			fail(fmt.Errorf("timed out waiting for the code to be entered"))
		}
	case "sync":
		check(mobile.Sync())
		printChats()
	case "chats":
		printChats()
	case "summarize", "ask":
		fs := flag.NewFlagSet(flag.Arg(0), flag.ExitOnError)
		chat := fs.String("chat", "", "chat id")
		unread := fs.Bool("unread", false, "unread only")
		since := fs.Duration("since", 0, "e.g. 24h")
		fs.Parse(args)
		req := map[string]any{"unread_only": *unread}
		if *chat != "" {
			req["chats"] = []string{*chat}
		}
		if *since > 0 {
			req["from"] = time.Now().Add(-*since).Unix()
		}
		check(mobile.Sync())
		var out string
		var err error
		if flag.Arg(0) == "ask" {
			req["question"] = strings.Join(fs.Args(), " ")
			b, _ := json.Marshal(req)
			out, err = mobile.Ask(string(b))
		} else {
			b, _ := json.Marshal(req)
			out, err = mobile.Digest(string(b))
		}
		check(err)
		var r struct {
			Text    string
			Count   int
			Summary json.RawMessage
		}
		json.Unmarshal([]byte(out), &r)
		fmt.Printf("(%d messages)\n\n%s\n", r.Count, r.Text)
		if len(r.Summary) > 0 {
			var v any
			json.Unmarshal(r.Summary, &v)
			b, _ := json.MarshalIndent(v, "", "  ")
			fmt.Println(string(b))
		}
	case "brief":
		text, err := mobile.BriefNow()
		check(err)
		fmt.Println(text)
	case "set":
		m := map[string]any{}
		for _, kv := range args {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				fail(fmt.Errorf("want key=value, got %q", kv))
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err == nil && k == "context_tokens" {
				m[k] = n
			} else if v == "true" || v == "false" {
				m[k] = v == "true"
			} else {
				m[k] = v
			}
		}
		b, _ := json.Marshal(m)
		check(mobile.SaveSettings(string(b)))
		fmt.Println(mobile.GetSettings())
	case "debug":
		var v any
		json.Unmarshal([]byte(mobile.Debug()), &v)
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Println(string(b))
	default:
		flag.Usage()
		os.Exit(2)
	}
}

func printChats() {
	out, err := mobile.Chats()
	check(err)
	var cs []struct {
		ID     string
		Name   string
		Unread int
	}
	json.Unmarshal([]byte(out), &cs)
	for _, c := range cs {
		badge := ""
		if c.Unread > 0 {
			badge = fmt.Sprintf(" (%d unread)", c.Unread)
		}
		fmt.Printf("%-32s %s%s\n", c.ID, c.Name, badge)
	}
}

func check(err error) {
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "wpass:", err)
	os.Exit(1)
}
