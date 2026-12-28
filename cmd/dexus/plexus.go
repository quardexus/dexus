// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/plexus"
	dexussrv "github.com/quardexus/dexus/server"
)

// openPlexus makes a Dexus without an embedding application a device of the
// peer-to-peer layer: the others can look after its modules.
func openPlexus(engine *dexussrv.Server, cfg *config.Config) error {
	dir := cfg.Server.PlexusDir
	if dir == "" {
		dir = filepath.Join("dexus-data", "plexus")
	}
	signer, err := plexus.LoadSigner(dir)
	if err != nil {
		return err
	}
	_, err = engine.OpenPlexus(dexussrv.PlexusOptions{Options: plexus.Options{Dir: dir, MarkDir: plexus.MarkDir(dir), Signer: signer}, Listen: cfg.Server.PlexusListen, Manage: true})
	return err
}

const plexusUsage = `Usage: dexus plexus <command>

  status                     contours, devices and connections
  create <name> [device]     start a new contour on this device
  invite <contour>           text that lets one device ask for admission
  join <invitation> [device] ask for admission; compare the code on both devices.
                             The others may then start and stop modules here
  accept <contour> on|off    let the other devices act on this one, or not
  admit <request>            let a waiting device in after comparing the codes
  refuse <request>           turn a waiting device away
  leave <contour>            remove a contour from this device
  run <contour> <device id> <tool> [json arguments]
                             use a tool of another device, such as modules.list

The Dexus of this folder must be running with server.plexus_listen set.`

// plexusCommand talks to the running Dexus.
func plexusCommand(configFile string, args []string, out io.Writer) error {
	if _, err := os.Stat(configFile); err != nil { // loading would create one here
		return fmt.Errorf("no configuration of a Dexus here: %w", err)
	}
	cfg, err := config.LoadFromFile(configFile)
	if err != nil {
		return err
	}
	arg := func(k int, fallback string) string {
		if k < len(args) {
			return args[k]
		}
		return fallback
	}
	host, _ := os.Hostname()
	var path string
	body := map[string]any{}
	switch arg(0, "") {
	case "status":
	case "create":
		path, body["name"], body["device"] = "found", arg(1, ""), arg(2, host)
	case "invite":
		path = "contours/" + arg(1, "") + "/invite"
	case "join":
		path, body["invite"], body["device"] = "join", arg(1, ""), arg(2, host)
	case "accept":
		on := arg(2, "")
		if on != "on" && on != "off" {
			return errors.New("say on or off")
		}
		path, body["on"] = "contours/"+arg(1, "")+"/accept", on == "on"
	case "admit":
		path, body["id"], body["rights"], body["history"] = "requests/admit", arg(1, ""), plexus.AllRights, true
	case "refuse":
		path, body["id"] = "requests/refuse", arg(1, "")
	case "run":
		call := plexus.Call{Tool: arg(3, "")}
		if raw := arg(4, ""); raw != "" {
			call.Args = json.RawMessage(raw)
		}
		path, body["node"], body["call"], body["wait"] = "contours/"+arg(1, "")+"/order", arg(2, ""), call, 20
	case "leave":
		path = "contours/" + arg(1, "") + "/leave"
	default:
		fmt.Fprintln(out, plexusUsage)
		return fmt.Errorf("unknown plexus command %q", arg(0, ""))
	}
	method, reader := http.MethodGet, io.Reader(nil)
	if path != "" {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method, reader = http.MethodPost, bytes.NewReader(raw)
	}
	request, err := http.NewRequest(method, "http://"+cfg.Server.LocalAddress()+"/v1/plexus/"+path, reader)
	if err != nil {
		return err
	}
	if token := strings.TrimSpace(cfg.Server.AdminToken); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	// No proxy of the environment: it would get the admin token.
	response, err := (&http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}).Do(request)
	if err != nil {
		return fmt.Errorf("the Dexus of %s does not answer: %w", configFile, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		var failed struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &failed) != nil || failed.Error == "" {
			return fmt.Errorf("the Dexus of %s answered %s", configFile, response.Status)
		}
		return errors.New(strings.TrimPrefix(failed.Error, "plexus: "))
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, strings.TrimSpace(pretty.String()))
	return err
}
