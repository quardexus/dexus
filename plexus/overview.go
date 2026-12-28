// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// NodeView is one member as this device sees it.
type NodeView struct {
	ID       NodeID    `json:"id"`
	Name     string    `json:"name"`
	Rights   []string  `json:"rights"`
	Self     bool      `json:"self,omitempty"`
	Keeper   bool      `json:"keeper,omitempty"`
	Online   bool      `json:"online"`
	Direct   bool      `json:"direct,omitempty"` // over an own connection, not through others
	Seen     time.Time `json:"seen,omitzero"`
	Passport *Passport `json:"passport,omitempty"`
}

// TaskView is a task and how far it got.
type TaskView struct {
	Task
	State  string `json:"state"` // waiting, running, done, failed, cancelled
	Holder NodeID `json:"holder,omitempty"`
	Epoch  uint64 `json:"epoch,omitempty"`
	Steps  int    `json:"steps"`
	Last   string `json:"last,omitempty"`
	Result string `json:"result,omitempty"`
	Moved  int64  `json:"moved,omitempty"` // when anything last happened to it
}

// Overview is the whole contour in one look.
type Overview struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Links    string        `json:"links"`
	Accept   bool          `json:"accept"`
	Readable bool          `json:"readable"`
	Member   bool          `json:"member"`
	Epoch    uint32        `json:"epoch"`
	Behind   uint64        `json:"behind,omitempty"` // records this device lost and waits for
	Nodes    []NodeView    `json:"nodes"`
	Tasks    []TaskView    `json:"tasks"`  // open, and the last closed ones; long texts are cut
	Open     []IntentState `json:"open"`   // deferred, waiting for a confirmation, unknown
	Recent   []IntentState `json:"recent"` // answered, newest first
	Faults   []Fault       `json:"faults"`
}

const (
	recentLimit = 50
	briefText   = 500 // characters of a task in an overview
)

// Contours lists the contours of this device.
func (n *Node) Contours() []string {
	out := []string{}
	for _, c := range n.all() {
		out = append(out, c.id)
	}
	return out
}

// Overview returns everything this device knows about a contour.
func (n *Node) Overview(contour string) (Overview, error) {
	c, err := n.contour(contour)
	if err != nil {
		return Overview{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	o := Overview{ID: c.id, Name: c.m.Name, Links: c.m.Links, Accept: c.accept, Readable: c.keys[c.m.Epoch] != nil, Member: !c.expelledSelf(),
		Epoch: c.m.Epoch, Behind: c.behind(), Nodes: c.devices(), Tasks: []TaskView{}, Open: []IntentState{}, Recent: []IntentState{}, Faults: []Fault{}}
	for id := range c.m.Active {
		o.Faults = append(o.Faults, c.v.faultsOf(id)...)
	}
	for _, t := range c.v.tasks {
		if t.known {
			o.Tasks = append(o.Tasks, c.taskView(t).brief())
		}
	}
	for _, i := range c.v.intents {
		if !i.known {
			continue
		}
		s := i.snapshot()
		if s.State == StateOpen || s.State == StateApproval || s.State == StateUnknown {
			o.Open = append(o.Open, s)
		} else {
			o.Recent = append(o.Recent, s)
		}
	}
	slices.SortFunc(o.Tasks, func(a, b TaskView) int { return compareInts(b.At, a.At, a.ID, b.ID) })
	closed := 0
	o.Tasks = slices.DeleteFunc(o.Tasks, func(t TaskView) bool {
		if t.State == "waiting" || t.State == "running" {
			return false
		}
		closed++
		return closed > recentLimit
	})
	slices.SortFunc(o.Open, func(a, b IntentState) int { return compareInts(a.At, b.At, a.ID, b.ID) })
	slices.SortFunc(o.Recent, func(a, b IntentState) int { return compareInts(answered(b), answered(a), a.ID, b.ID) })
	slices.SortFunc(o.Faults, func(a, b Fault) int { return compareInts(b.At, a.At, a.ID, b.ID) })
	o.Recent = o.Recent[:min(len(o.Recent), recentLimit)]
	return o, nil
}

// Devices lists the members of a contour as this device sees them.
func (n *Node) Devices(contour string) ([]NodeView, error) {
	c, err := n.contour(contour)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.devices(), nil
}

func (c *contour) devices() []NodeView {
	n, out := c.n, make([]NodeView, 0, len(c.m.Active))
	for id, m := range c.m.Active {
		v := NodeView{ID: id, Name: m.Name, Rights: m.Rights, Self: id == n.id, Keeper: id == c.m.Keeper, Online: n.sees(c.id, id)}
		if p, ok := c.v.passports[id]; ok {
			v.Passport = &p.value
		}
		n.mu.Lock()
		v.Seen = n.seen[c.id][id].at
		l := n.links[id]
		v.Direct = l != nil && l.alive() && l.has[c.id]
		n.mu.Unlock()
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b NodeView) int { return strings.Compare(a.Name+string(a.ID), b.Name+string(b.ID)) })
	return out
}

func answered(i IntentState) int64 {
	if i.Receipt != nil {
		return i.Receipt.At
	}
	return i.At
}

func compareInts(a, b int64, x, y string) int {
	if a != b {
		if a < b {
			return -1
		}
		return 1
	}
	return strings.Compare(x, y)
}

func (c *contour) taskView(t *taskView) TaskView {
	last, steps := c.baton(t), c.progress(t)
	v := TaskView{Task: t.Task, State: "waiting", Holder: last.Holder, Epoch: last.Epoch, Steps: len(steps), Moved: t.At}
	if v.Holder != "" {
		v.State = "running"
	}
	if len(steps) > 0 {
		v.Last, v.Moved = steps[len(steps)-1].Text, steps[len(steps)-1].At
	}
	if f := c.finished(t); f != nil {
		v.State, v.Result, v.Moved = f.State, f.Text, f.At
	}
	return v
}

// brief leaves the long texts to TaskOf.
func (v TaskView) brief() TaskView {
	for _, text := range []*string{&v.Text, &v.Last, &v.Result} {
		if r := []rune(*text); len(r) > briefText {
			*text = string(r[:briefText]) + "…"
		}
	}
	return v
}

// TaskDetail is a task with its saved steps and orders.
type TaskDetail struct {
	TaskView
	Progress []Step        `json:"progress"`
	Orders   []IntentState `json:"orders"`
}

// TaskOf returns one task in full.
func (n *Node) TaskOf(contour, id string) (TaskDetail, error) {
	c, err := n.contour(contour)
	if err != nil {
		return TaskDetail{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.v.tasks[id]
	if t == nil || !t.known {
		return TaskDetail{}, errors.New("plexus: no such task")
	}
	return TaskDetail{c.taskView(t), c.progress(t), snapshots(t.intents)}, nil
}

// Order sends an action to a device. With wait it returns the answer, or the
// still open order when ctx ends first: the order stays and is carried out
// when the device can.
func (n *Node) Order(ctx context.Context, contour string, a Action, wait bool) (IntentState, error) {
	c, err := n.contour(contour)
	if err != nil {
		return IntentState{}, err
	}
	i, err := c.order(a)
	if err != nil || i.State != StateOpen || !wait {
		return i, err
	}
	return c.wait(ctx, i.ID, a.Session)
}

// Answer waits for the answer to an earlier order.
func (n *Node) Answer(ctx context.Context, contour, intent, session string) (IntentState, error) {
	c, err := n.contour(contour)
	if err != nil {
		return IntentState{}, err
	}
	return c.wait(ctx, intent, session)
}

// History returns the last changes of a resource, newest first.
func (n *Node) History(contour string, node NodeID, resource string) ([]IntentState, error) {
	c, err := n.contour(contour)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []IntentState{}
	if chain := c.v.chains[chainKey(node, resource)]; chain != nil {
		for _, step := range slices.Backward(chain.log) {
			if i := c.v.intents[step.intent]; i != nil && i.known {
				out = append(out, i.snapshot())
			} else {
				out = append(out, IntentState{State: step.cause, Receipt: &Receipt{State: step.cause, Links: []Link{step.Link}, At: step.at}})
			}
		}
	}
	return out, nil
}

func (n *Node) in(id string, do func(*contour) error) error {
	c, err := n.contour(id)
	if err != nil {
		return err
	}
	return do(c)
}

// Recall withdraws an order of this device that has not been started.
func (n *Node) Recall(where, intent string) error {
	return n.in(where, func(c *contour) error { return c.recall(intent) })
}

// Approve confirms or refuses exactly the order a person has seen.
func (n *Node) Approve(where, intent, sum string, allow bool) error {
	return n.in(where, func(c *contour) error { return c.approve(intent, sum, allow) })
}

// Decide settles an unknown outcome after somebody looked at the result.
func (n *Node) Decide(where, intent string, happened bool) error {
	return n.in(where, func(c *contour) error { return c.decide(intent, happened) })
}

// Give puts a task into a contour; whoever can think about it takes it.
func (n *Node) Give(contour string, t Task) (Task, error) {
	c, err := n.contour(contour)
	if err != nil {
		return t, err
	}
	return c.give(t)
}

// Cancel closes a task that is not needed any more.
func (n *Node) Cancel(where, task, text string) error {
	return n.in(where, func(c *contour) error { return c.finish(task, 0, TaskCancelled, text) })
}

// Report shows an error of this device to every contour it is in. An empty text
// says that the source is well again.
func (n *Node) Report(source, text string) {
	for _, c := range n.all() {
		c.mu.Lock()
		if c.keys[c.m.Epoch] != nil && !c.expelledSelf() && c.behind() == 0 {
			c.fault(source, text)
		}
		c.mu.Unlock()
	}
}

// SetPassport tells the contours what this device is and offers.
func (n *Node) SetPassport(p Passport) {
	n.mu.Lock()
	n.passport = p
	n.mu.Unlock()
	for _, c := range n.all() {
		c.mu.Lock()
		n.tellPassport(c)
		c.mu.Unlock()
	}
}

func (n *Node) tellPassport(c *contour) {
	n.mu.Lock()
	p := n.passport
	n.mu.Unlock()
	mine, _ := json.Marshal(p)
	last, _ := json.Marshal(c.v.passports[n.id].value)
	if string(mine) == string(last) || c.keys[c.m.Epoch] == nil || c.expelledSelf() || c.behind() > 0 {
		return
	}
	if err := c.commit(item{kindPassport, p}); err != nil {
		n.o.Log("plexus: passport: %v", err)
	}
}

// Expel removes a member and changes the contour key.
func (n *Node) Expel(where string, id NodeID) error {
	return n.in(where, func(c *contour) error { return c.expel(id) })
}

// Permit changes the rights of a member.
func (n *Node) Permit(where string, id NodeID, rights []string) error {
	if err := validRights(rights); err != nil {
		return err
	}
	return n.in(where, func(c *contour) error {
		c.mu.Lock()
		m, ok := c.m.Active[id]
		c.mu.Unlock()
		if !ok {
			return errNoNode
		}
		m.Rights = rights
		return c.admit(m, false) // what was written before stays as it was: open or closed to it
	})
}

// Configure changes the name or the link policy of a contour.
func (n *Node) Configure(where, name, links string) error {
	return n.in(where, func(c *contour) error {
		return c.amend("policy", func(e *entry, m *members) error {
			e.Name, e.Links = name, links
			if name != "" {
				return validName(name)
			}
			return nil
		})
	})
}

// Hand gives the membership book of a contour to another member.
func (n *Node) Hand(where string, keeper NodeID) error {
	return n.in(where, func(c *contour) error {
		return c.amend("keeper", func(e *entry, m *members) error { e.Keeper = keeper; return nil })
	})
}

// Accept decides whether the members may act on this device.
func (n *Node) Accept(where string, on bool) error {
	return n.in(where, func(c *contour) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		old := c.accept
		c.accept = on
		if err := c.save(); err != nil {
			c.accept = old
			return err
		}
		c.touch()
		return nil
	})
}

// AcceptLoss is a person's word that the lost records of this device will not
// come back. From then on it treats older orders as possibly done.
func (n *Node) AcceptLoss(where string) error {
	return n.in(where, func(c *contour) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.behind() == 0 {
			return nil
		}
		given := map[string]uint64{}
		maps.Copy(given, c.mark.Given)
		for launch, n := range c.mark.Feeds {
			given[launch] = max(given[launch], n)
		}
		if err := c.renew(); err != nil {
			return err
		}
		c.mark.Given = given // whoever goes on showing them does not hold this device up again
		c.n.saveMark(c.id, c.mark)
		return nil
	})
}

// Online lists the members that can be reached now.
func (n *Node) Online(contour string) []NodeID {
	c, err := n.contour(contour)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	ids := slices.Sorted(maps.Keys(c.m.Active))
	c.mu.Unlock()
	return slices.DeleteFunc(ids, func(id NodeID) bool { return !n.sees(contour, id) })
}
