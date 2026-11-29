// detour-warp carries IP packets over Cloudflare WARP's MASQUE protocol for
// the Android app, which runs it as a child process and talks to it over
// stdin and stdout. It exits when stdin closes, so it never outlives the app.
//
// The first line on stdin is a JSON request, answered with a JSON line. After
// "run", both sides exchange packets with a 2-byte big-endian length in front.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
)

type request struct {
	Op      string   `json:"op"` // "register" or "run"
	Account *account `json:"account,omitempty"`
}

type response struct {
	Error   string   `json:"error,omitempty"`
	Account *account `json:"account,omitempty"`
	Via     string   `json:"via,omitempty"`
}

func main() {
	log.SetOutput(os.Stderr)
	in := bufio.NewReaderSize(os.Stdin, 64<<10)
	line, err := in.ReadBytes('\n')
	if err != nil {
		os.Exit(2)
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		reply(response{Error: "bad request"})
		return
	}
	switch {
	case req.Op == "register":
		acc, err := register()
		if err != nil {
			reply(response{Error: err.Error()})
			return
		}
		reply(response{Account: acc})
	case req.Op == "run" && req.Account != nil:
		d, err := newDialer(req.Account)
		if err != nil {
			reply(response{Error: err.Error()})
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		conn, err := d.dial(ctx)
		if err != nil {
			reply(response{Error: err.Error()})
			return
		}
		reply(response{Via: d.via})
		newTunnel(d.dial, in, os.Stdout).run(ctx, conn)
	default:
		reply(response{Error: "bad request"})
	}
}

func reply(r response) {
	b, _ := json.Marshal(r)
	fmt.Fprintf(os.Stdout, "%s\n", b)
}
