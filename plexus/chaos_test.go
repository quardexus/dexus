// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// chaos drives the real nodes through cuts, crashes, sleep and restores from
// old copies, and checks what must hold whatever happens.
type chaos struct {
	*fixture
	mu     sync.Mutex
	rng    *rand.Rand
	copies map[*device]string
	disks  map[*device]map[string][]string
	bad    []string
	count  map[string]int
	story  []string // what happened, to explain a failure
}

func (x *chaos) tell(format string, args ...any) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.story = append(x.story, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

// told is the part of the story about some words.
func (x *chaos) told(words ...string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []string
	for _, line := range x.story {
		if slices.ContainsFunc(words, func(w string) bool { return strings.Contains(line, w) }) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// self is what a device knows about itself.
func (x *chaos) self(d *device) string {
	c, err := d.Node.contour(x.contour)
	if err != nil {
		return err.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("launch %s start %d gen %d behind %d book %d mark %+v", c.own.Launch[:6], c.starts+1, c.v.gens[d.ID()], c.behind(), c.m.Rev, c.mark)
}

func (x *chaos) random(n int) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.rng.Intn(n)
}

func (x *chaos) counted(what string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.count[what]++
}

func (x *chaos) wrong(format string, args ...any) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.bad = append(x.bad, fmt.Sprintf(format, args...))
}

type planned struct {
	node   int
	tool   string
	res    string
	item   string
	rename bool // a new holder calls the same step differently
}

// carryPlan is the "agent": it goes through the steps of a task and trusts
// only answers.
func (x *chaos) carryPlan(d *device) func(ctx context.Context, r *Run) {
	return func(ctx context.Context, r *Run) {
		var plan []planned
		if json.Unmarshal([]byte(r.Task.Text), &plan) != nil {
			return
		}
		for k, p := range plan {
			for {
				time.Sleep(time.Duration(500+rand.New(rand.NewSource(int64(k))).Intn(1500)) * time.Millisecond) // a thought
				if ctx.Err() != nil {
					return
				}
				done, unknown, mine := false, false, ""
				for _, o := range r.Orders() {
					if o.Agent != fmt.Sprint(k) {
						continue
					}
					switch o.State {
					case StateOK, StateRepeat:
						done = true
					case StateUnknown:
						unknown = true
					case StateOpen:
						if o.By == d.ID() {
							mine = o.ID
						}
					}
				}
				if done {
					if mine != "" {
						_ = d.Recall(r.Contour(), mine)
					}
					break
				}
				if unknown || mine != "" {
					continue // wait for the owner or for a person
				}
				step := fmt.Sprintf("%s/%d", r.Task.ID, k)
				if p.rename && r.Epoch > 1 {
					step += fmt.Sprintf("/%d", r.Epoch)
				}
				wait, cancel := context.WithTimeout(ctx, 20*time.Second)
				// Another device may restart while this task is running.
				// Its signing key survives restarts, the Node pointer does not.
				target := IDOf(NewSigner(x.devices[p.node].key).Public())
				_, _ = r.Order(wait, Action{Node: target, Step: step, Agent: fmt.Sprint(k), Session: r.Task.ID + fmt.Sprint(r.Epoch), Call: callOf(p.tool, p.res, p.item)})
				cancel()
			}
			if r.Save(fmt.Sprintf("step %d is done", k), nil) != nil {
				return
			}
		}
		_ = r.Finish(TaskDone, "all steps are done")
	}
}

// watch checks every action at the moment it happens.
func (x *chaos) watch(d *device) func(Call) *Outcome {
	return func(call Call) *Outcome {
		x.counted("actions")
		c, err := d.Node.contour(x.contour)
		if err != nil {
			return nil
		}
		_, resources, _ := d.host.Plan(d.ID(), call)
		x.tell("%s does %s %s for %s: %s", d.name, call.Tool, call.Args, x.behindIt(d), x.self(d))
		c.mu.Lock()
		for _, r := range resources {
			head := c.v.head(d.ID(), r)
			if now := d.host.Look(context.Background(), r); head.Digest != "" && now != "" && head.Digest != now {
				x.wrong("I2: %s acted on %s blindly", d.name, r)
			}
		}
		c.mu.Unlock()
		if x.random(100) < 3 { // the power goes off around the action
			d.dead.Store(true)
			x.counted("power cuts")
			if x.random(2) == 0 {
				return &Outcome{Error: "power"}
			}
		}
		return nil
	}
}

// known tells what the author of an order has of its task.
func (x *chaos) known(by NodeID, task string) (out string) {
	for _, d := range x.devices {
		if d.ID() != by || x.down(d) {
			continue
		}
		c, err := d.Node.contour(x.contour)
		if err != nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, i := range c.v.task(task).intents {
			out += fmt.Sprintf(" %s known %v step %s %s;", i.ID, i.known, i.Agent, i.state())
		}
		for id := range c.v.sealed {
			out += fmt.Sprintf(" cannot read %s;", id.Short())
		}
		for epoch, list := range c.locked {
			out += fmt.Sprintf(" %d records of key %d wait, it has key %d;", len(list), epoch, c.m.Epoch)
		}
	}
	return
}

// behindIt describes the order a device carries out right now.
func (x *chaos) behindIt(d *device) string {
	d.host.mu.Lock()
	id := d.host.ran[len(d.host.ran)-1].Intent
	d.host.mu.Unlock()
	c, err := d.Node.contour(x.contour)
	if err != nil {
		return id
	}
	c.mu.Lock()
	i := c.v.intents[id]
	if i == nil {
		c.mu.Unlock()
		return id
	}
	by, task := i.By, i.Task
	c.mu.Unlock()
	author := x.known(by, task)
	c.mu.Lock()
	defer c.mu.Unlock()
	out := fmt.Sprintf("%s by %s gen %d, task gen %d", id, i.By.Short(), i.Gen, c.v.task(i.Task).Gens[d.ID()])
	for _, other := range c.v.effects[effectKey(i.Owner, i.Effect)] {
		if a := other.answerOf(d.ID()); other != i {
			out += fmt.Sprintf(", %s gen %d started %v %s", other.ID, other.Gen, a.started, other.state())
			if a.receipt != nil {
				out += fmt.Sprintf(" at %d.%d seen %v unseen %v", a.receipt.Gen, a.receipt.N, other.seen, other.unseen)
			}
		}
	}
	return out + "; its author has" + author
}

func (x *chaos) someone() *device { return x.devices[x.random(len(x.devices))] }

func (x *chaos) down(d *device) bool { return d.Node == nil || d.Node.ctx.Err() != nil }

func (x *chaos) wake(d *device) {
	d.host.override(x.watch(d))
	d.host.carry = x.carryPlan(d)
	d.start()
	x.tell("%s starts: %s", d.name, x.self(d))
}

func (x *chaos) step(faults bool) {
	for _, d := range x.devices {
		if d.dead.Load() && !x.down(d) {
			d.crash()
		}
	}
	if !faults {
		return
	}
	switch d := x.someone(); x.random(16) {
	case 0, 1, 2:
		if other := x.someone(); other != d {
			up := x.random(3) > 0
			x.net.set(d.name, other.name, up)
		}
	case 3:
		if !x.down(d) {
			x.counted("stops")
			x.tell("%s stops: %s", d.name, x.self(d))
			if x.random(2) == 0 {
				d.crash()
			} else {
				d.stop()
			}
		}
	case 4, 5, 6:
		if x.down(d) {
			if x.copies[d] != "" && x.random(4) == 0 {
				d.restore(x.copies[d])
				d.host.disk = cloneDisk(x.disks[d])
				x.counted("restores")
				x.tell("%s is restored from its copy", d.name)
				if d == x.devices[0] && x.random(2) == 0 {
					x.forgetBook(d)
				}
			}
			x.wake(d)
		}
	case 7:
		if x.down(d) { // a copy of a stopped device: journal and disk belong together
			x.copies[d], x.disks[d] = d.snapshot(), cloneDisk(d.host.disk)
			x.tell("%s is copied", d.name)
		}
	case 8:
		d.host.mu.Lock()
		d.host.think = x.random(3) > 0
		d.host.mu.Unlock()
	case 9:
		d.host.mu.Lock()
		res := fmt.Sprintf("file%d", x.random(2))
		d.host.disk[res] = append(d.host.disk[res], "by hand "+randomID(""))
		d.host.mu.Unlock()
		x.counted("manual changes")
	case 10, 11:
		if !x.down(d) {
			x.give(d)
		}
	case 12:
		d.full.Store(!d.full.Load())
	case 13:
		if d != x.devices[0] && !x.down(d) && x.random(3) == 0 {
			x.leave(d)
		}
	case 14:
		if !x.down(d) && x.random(4) == 0 {
			x.cancelSomething(d)
		}
	case 15:
		if keeper := x.devices[0]; !x.down(keeper) && keeper.Configure(x.contour, fmt.Sprint("name ", x.random(1000)), "") == nil {
			x.counted("renamed")
		}
	}
}

// forgetBook makes a keeper restored from a copy believe that its list of
// devices is the last one.
func (x *chaos) forgetBook(d *device) {
	m := (&Node{o: Options{MarkDir: d.dir + "-marks"}}).loadMark(x.contour)
	m.Book = 0
	(&Node{o: Options{MarkDir: d.dir + "-marks", Log: func(string, ...any) {}}}).saveMark(x.contour, m)
	x.counted("lists forgotten")
}

// leave takes a device out of the contour; people bring it back later.
func (x *chaos) leave(d *device) {
	x.tell("%s leaves: %s", d.name, x.self(d))
	if d.Leave(x.contour) != nil {
		return
	}
	x.counted("left")
	keeper := x.devices[0]
	if !x.down(keeper) && x.random(2) == 0 && keeper.Expel(x.contour, d.ID()) == nil {
		x.counted("removed")
		x.tell("%s is removed", d.name)
	}
}

func (x *chaos) cancelSomething(d *device) {
	o, err := d.Overview(x.contour)
	if err != nil {
		return
	}
	for _, task := range o.Tasks {
		if task.State == "running" || task.State == "waiting" {
			if d.Cancel(x.contour, task.ID, "not needed") == nil {
				x.counted("cancelled")
			}
			return
		}
	}
}

// bringBack lets devices that left in again.
func (x *chaos) bringBack() {
	keeper := x.devices[0]
	if x.down(keeper) {
		return
	}
	for _, d := range x.devices[1:] {
		if x.down(d) {
			continue
		}
		// It was removed, or let in on a list that was given up: then nobody else knows it.
		o, err := d.Overview(x.contour)
		_, _, listed := keeper.bookOf(x.contour)
		if err == nil && (!o.Member || !strings.Contains(listed, d.name)) {
			x.tell("%s is not on the list", d.name)
			_ = d.Leave(x.contour)
		}
		if len(d.Contours()) > 0 {
			continue
		}
		if s := d.joinState(x.contour).State; s == "connecting" || s == "waiting" {
			continue
		}
		if text, _, err := keeper.Invite(x.contour, []string{keeper.name + ":1"}); err == nil {
			_, _ = d.Join(text, d.name, "", true)
			x.tell("%s is invited", d.name)
		}
	}
	for _, r := range keeper.JoinRequests() {
		if keeper.Admit(r.ID, AllRights, true) == nil {
			x.counted("let in again")
			x.tell("the keeper lets %s in: %s", r.Name, x.self(keeper))
		}
	}
}

func cloneDisk(disk map[string][]string) map[string][]string {
	out := map[string][]string{}
	for k, v := range disk {
		out[k] = slices.Clone(v)
	}
	return out
}

func (x *chaos) give(d *device) {
	var plan []planned
	for k := range 1 + x.random(4) {
		p := planned{node: x.random(len(x.devices)), item: fmt.Sprintf("%s-%d", randomID(""), k)}
		switch x.random(3) {
		case 0:
			p.tool, p.res = "add", fmt.Sprintf("file%d", x.random(2))
		case 1:
			p.tool, p.res = "send", "mail"
		case 2:
			p.tool, p.res, p.rename = "order", fmt.Sprintf("shop%d", x.random(2)), x.random(4) == 0
		}
		plan = append(plan, p)
	}
	raw, _ := json.Marshal(plan)
	if _, err := d.Give(x.contour, Task{Title: "plan", Text: string(raw)}); err == nil {
		x.counted("tasks")
	}
}

func (p planned) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{p.node, p.tool, p.res, p.item, p.rename})
}

func (p *planned) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, &[]any{&p.node, &p.tool, &p.res, &p.item, &p.rename})
}

// people settle what only a person can: lost records and unknown outcomes.
func (x *chaos) people() {
	x.bringBack()
	for _, d := range x.devices {
		if x.down(d) {
			continue
		}
		o, err := d.Overview(x.contour)
		if err != nil {
			continue
		}
		if o.Behind > 0 && time.Since(d.born(x.contour)) > 2*time.Minute {
			x.tell("%s has lost records for good: %s", d.name, x.self(d))
			if d.AcceptLoss(x.contour) == nil {
				x.counted("losses accepted")
			}
		}
		for _, i := range o.Open {
			if i.State != StateUnknown {
				continue
			}
			a := d.host.args(i.Call)
			x.world.mu.Lock()
			happened := x.outside[a.Res+"/"+a.Item] > 0
			x.world.mu.Unlock()
			x.tell("%s says about %s of %s: happened %v", d.name, i.Call.Args, i.ID, happened)
			if d.Decide(x.contour, i.ID, happened) == nil {
				x.counted("decided by a person")
			}
		}
	}
}

func (d *device) born(contour string) time.Time {
	c, err := d.Node.contour(contour)
	if err != nil {
		return time.Now()
	}
	return c.born
}

// why tells what happened around an action and to the device that did it.
func (x *chaos) why(what string) string {
	_, item, _ := strings.Cut(what, "/")
	first, _, _ := strings.Cut(x.told(item), "\n")
	words := []string{item}
	if fields := strings.Fields(first); len(fields) > 1 {
		for _, event := range []string{"stops", "is restored", "is copied", "starts", "leaves", "is removed", "is invited", "has lost"} {
			words = append(words, " "+fields[1]+" "+event)
		}
	}
	return x.told(words...)
}

func (x *chaos) check(when string) {
	x.world.mu.Lock()
	defer x.world.mu.Unlock()
	for what, n := range x.outside {
		if n > 1 {
			x.wrong("I1: %s happened %d times (%s)\n%s", what, n, when, x.why(what))
		}
	}
	for _, d := range x.devices {
		d.host.mu.Lock()
		for res, list := range d.host.disk {
			sorted := slices.Sorted(slices.Values(list))
			if len(slices.Compact(slices.Clone(sorted))) != len(sorted) {
				x.wrong("I5: %s wrote twice into %s (%s)", d.name, res, when)
			}
		}
		d.host.mu.Unlock()
	}
}

func runChaos(t *testing.T, seed int64) (bad []string, count map[string]int) {
	synctest.Test(t, func(t *testing.T) {
		x := &chaos{fixture: newFixture(t), rng: rand.New(rand.NewSource(seed)), copies: map[*device]string{},
			disks: map[*device]map[string][]string{}, count: map[string]int{}}
		x.quiet = true
		for k := range 2 + x.rng.Intn(3) {
			d := x.device(string(rune('a' + k)))
			d.host.exec, d.host.carry = x.watch(d), x.carryPlan(d)
		}
		x.join(x.devices[0], x.devices[1:]...)
		if err := x.devices[0].Configure(x.contour, "", LinksSticky); err != nil {
			t.Fatal(err)
		}
		x.agree()
		for range 360 {
			x.step(true)
			if x.random(4) == 0 {
				x.people()
			}
			time.Sleep(time.Duration(500+x.random(4000)) * time.Millisecond)
			synctest.Wait()
		}
		x.check("under faults")
		// The storm is over: everybody is on, all paths work, people answer.
		for _, a := range x.devices {
			for _, b := range x.devices {
				x.net.set(a.name, b.name, true)
			}
			a.host.mu.Lock()
			a.host.think = true
			a.host.mu.Unlock()
			a.full.Store(false)
		}
		settled := func() bool {
			first, book := "", ""
			for k, d := range x.devices {
				if x.down(d) {
					return false
				}
				o, err := d.Overview(x.contour)
				if err != nil || o.Behind > 0 || len(o.Open) > 0 {
					return false
				}
				for _, task := range o.Tasks {
					if task.State != TaskDone && task.State != TaskCancelled {
						return false
					}
				}
				_, head, _ := d.bookOf(x.contour)
				if p := d.picture(x.contour); k == 0 {
					first, book = p, head
				} else if p != first || head != book {
					return false
				}
			}
			return true
		}
		calm := 0 // one look is not enough: a device may be about to write something down
		for range 900 {
			x.step(false)
			for _, d := range x.devices {
				if x.down(d) {
					x.wake(d)
				}
			}
			x.people()
			if calm++; !settled() {
				calm = 0
			}
			if calm == 3 {
				break
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		if calm < 3 {
			x.wrong("I3/I4: not settled after the storm\n%s", x.differences())
		}
		x.check("at the end")
		bad, count = x.bad, x.count
		x.close()
	})
	return bad, count
}

func chaosRuns(def int) (runs int, seed int64) {
	runs, seed = def, 1
	if v, err := strconv.Atoi(os.Getenv("PLEXUS_RUNS")); err == nil {
		runs = v
	}
	if v, err := strconv.ParseInt(os.Getenv("PLEXUS_SEED"), 10, 64); err == nil {
		seed = v
	}
	return runs, seed
}

func TestChaos(t *testing.T) {
	runs, seed := chaosRuns(24)
	for k := range runs {
		t.Run(fmt.Sprint(seed+int64(k)), func(t *testing.T) {
			t.Parallel()
			bad, count := runChaos(t, seed+int64(k))
			t.Log(count)
			if len(bad) > 0 {
				t.Fatal(strings.Join(bad[:min(len(bad), 5)], "\n"))
			}
		})
	}
}
