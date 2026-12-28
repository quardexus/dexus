// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// mutants are the rules of the protocol, each taken out in turn. A test that
// stays green without a rule proves nothing about it.
var mutants = []struct{ name, file, rule, without, tests string }{
	{"the author has seen the last change", "owner.go", "if fresh := c.news(i, resources); fresh != nil {", "if fresh := c.news(i, resources); fresh != nil && false {", ""},
	{"a step is not done twice", "owner.go", "\t\tif other == i {\n\t\t\tcontinue", "\t\tif true {\n\t\t\tcontinue", ""},
	{"the disk is compared before acting", "owner.go", "if head.Digest == \"\" || now[r] == \"\" || head.Digest == now[r] {\n\t\t\tcontinue", "if true {\n\t\t\tcontinue", ""},
	{"nothing starts before the comparison", "owner.go", "maps.Keys(c.unchecked)) {\n\t\tblocked[r] = true\n", "maps.Keys(c.unchecked)) {\n", "TestRollbackWaits"},
	{"the comparison waits for the order behind a change", "owner.go", "!sure && time.Since(c.returned) < c.n.o.Patience; later", "!sure && false; later", "TestRollbackWaits"},
	{"the clock does not order the words of a device", "record.go", "h.Start, h.Seq, h.Launch, h.Author)", "h.At, h.Seq, h.Launch, h.Author)", "TestLastWord"},
	{"silence is announced", "node.go", "if !p.gone && time.Since(p.at) > n.o.Patience {", "if false && !p.gone && time.Since(p.at) > n.o.Patience {", "TestHostHears"},
	{"a restored device waits for its records", "owner.go", "if c.behind() > 0 {\n\t\treturn // first", "if false {\n\t\treturn // first", ""},
	{"every start opens a new feed", "contour.go", "feedID{n.id, randomID(\"l\")}", "feedID{n.id, \"l00000000000000000000\"}", ""},
	{"the later answer counts, not the later to arrive", "view.go", "cmp.Or(cmp.Compare(b.Gen, a.Gen), cmp.Compare(b.N, a.N), cmp.Compare(bOrder, aOrder)) > 0", "true", ""},
	{"after a loss older work is looked at first", "owner.go", "if done == CannotTell && c.older(i) {", "if done == CannotTell && c.older(i) && false {", "TestLostForGood"},
	{"an unknown outcome is not repeated", "owner.go", "\t\tstate := StateUnknown\n", "\t\tstate := StateAbsent\n", ""},
	{"danger needs another device", "owner.go", "|| node == i.By && i.By != i.Owner", "", "TestDangerousOrder|TestForgedSecond"},
	{"an order is carried out as it was checked", "owner.go", " || live.from != i.from", "", "TestOrderIsCarriedOut"},
	{"a confirmation repeats what was shown", "act.go", "if sum != i.sum() {", "if false {", "TestConfirmationRepeats"},
	{"a signature covers what was shown", "owner.go", "|| a.Sum != i.sum()", "", "TestApprovalCovers"},
	{"an expelled device is cut off", "members.go", "return ok && seq <= cut[feed]", "return ok && (seq <= cut[feed] || true)", "TestExpelled|TestLateRecords"},
	{"the key changes with the members", "contour.go", "delete(to, e.Member.ID)\n", "\n", "TestExpelled"},
	{"records the neighbours have of this device are lost ones", "sync.go", "\t\tc.inquireOf(l.peer)", "\t\t//", "TestLostRecordsStop"},
	{"a device that left knows that it was there", "join.go", "err == nil || admissions > 1 ||", "admissions > 1 ||", "TestDeviceThatLeft"},
	{"the list shows that a device was there", "join.go", "admissions > 1 ||", "admissions > 9 ||", "TestDeviceThatLeft"},
	{"a founder was there too", "join.go", "(e.Op == \"admit\" || e.Op == \"found\") && e.Member.ID == n.id", "e.Op == \"admit\" && e.Member.ID == n.id", "TestDeviceThatLeft"},
	{"a keeper knows how long its list was", "contour.go", "lost := max(c.mark.Book, c.m.Rev) - c.m.Rev", "lost := uint64(0)", "TestKeeperFrom"},
	{"a list handed on does not give way", "members.go", "if mine || theirs {\n\t\treturn mine && !theirs\n\t}", "_, _ = mine, theirs", "TestFormerKeeper"},
	{"former keys are shared", "contour.go", "if len(f.Keys) > 0 && c.keys", "if false && c.keys", "TestTwoLists"},
	{"only the right to order makes a task", "tasks.go", "return c.can(t.By, RightCommand) && (t.By", "return (t.By", "TestTasksFollow"},
	{"words about a task need the right", "tasks.go", "return c.m.entitled(w, RightCommand)", "return true", "TestTasksFollow"},
	{"a right withdrawn later leaves what was said", "tasks.go", "return c.m.entitled(w, RightCommand)", "return c.can(w.by, RightCommand)", "TestRightWithdrawn"},
	{"a holder without the right is nobody", "tasks.go", "if !c.can(last.Holder, RightCommand) {", "if false {", "TestRightWithdrawn"},
	{"orders of a former holder do not start", "owner.go", "if i.Epoch > 0 && i.Epoch < c.baton(t).Epoch {", "if false {", "TestOrderOfTheFormer"},
	{"orders of a cancelled task do not start", "owner.go", "if f := c.finished(t); f != nil && f.State == TaskCancelled {", "if f := c.finished(t); f != nil && false {", "TestOrderOfACancelled"},
	{"the failure of a former holder does not count", "tasks.go", "(last.State != TaskFailed || last.Epoch >= c.baton(t).Epoch)", "true", "TestFailureOfTheFormer"},
	{"an order belongs to its author", "view.go", "if in.ID != ownedID(\"i\", h.Author, in.Nonce) || in.Effect", "if in.Effect", "TestOrderNumber"},
	{"no news is built on hearsay", "act.go", "case ok && last.Told && last.after(now):\n\t\t\tstale = true", "case false:\n\t\t\tstale = true", "TestOrderWaitsForTheStory"},
	{"a look at a device counts at once", "act.go", "now = last.Base // it looked", "stale = true // it looked", "TestOrderBuildsOn"},
	{"unreadable records leave no gap for ever", "view.go", "if !sealed {\n\t\t\t\tbreak\n\t\t\t}", "if true {\n\t\t\t\tbreak\n\t\t\t}", "TestNewcomer"},
	{"\"it did not happen\" is about one doubt", "owner.go", "!stale && c.can(node, RightApprove) && about == doubt{a.receipt.Gen, a.receipt.N}", "(!stale || true) && c.can(node, RightApprove) && a.receipt != nil && about.N >= 0", "TestVerdictIsAbout"},
	{"a look before another loss does not count", "owner.go", "r.State == StateAbsent && r.Gen >= gen {", "r.State == StateAbsent {", "TestLookBeforeAnotherLoss"},
	{"an order in approval can be withdrawn", "view.go", "(a.receipt == nil || a.receipt.State == StateApproval)", "a.receipt == nil", "TestOrderInApproval"},
	{"greetings are repeated", "contour.go", "\t\tc.greetAll()\n\t\tc.shareKeys()\n", "\t\tc.greeted = time.Now()\n", "TestRecordTheDisk|TestExpulsionTheDisk"},
	{"silence ends a request", "contour.go", "c.answered(l, true, nil)", "_ = l", "TestEmptyPromises"},
	{"an empty promise is not asked for at once", "sync.go", "(bad || nothing || silent) &&", "(bad || nothing || true) && silent &&", "TestEmptyPromises|TestUnreadable"},
	{"a lost answer is asked for again", "rpc.go", "if time.Since(asked) >= n.o.Patience {", "if time.Since(asked) < 0 {", "TestAnswerLost"},
	{"a copy knows where it is whole", "rpc.go", "for end, ok := early[got]; ok; end, ok = early[got] {\n\t\t\tdelete(early, got)\n\t\t\tgot = end\n\t\t}", "got += int64(len(p.data))", "TestBrokenCopy"},
	{"a neighbour hears its own last beat", "node.go", "if id == to.peer || p.via != to", "if id != to.peer && p.via != to", "TestClockThat"},
	{"what a conversation saw is kept", "node.go", "\t\tif c.unsaved {\n\t\t\tc.saveSightings()\n\t\t}\n", "", "TestConversation"},
	{"answers that waited follow each other", "contour.go", "c.commit(c.relink(c.owed[0]))", "c.commit(c.owed[0])", "TestAnswersThatWait"},
	{"any answer fits into a record", "contour.go", "if _, err := encodeBody(it.kind, r); err != nil {", "if false {", "TestAnyAnswer"},
	{"old orders wait for the others", "owner.go", "return early && !c.n.thisStart(i.Heard) }", "return false }", "TestOrderThatComesBefore|TestNewOrderDoes"},
	{"new orders do not wait", "owner.go", "return early && !c.n.thisStart(i.Heard) }", "return early }", "TestNewOrderDoes"},
	{"a new order does not overtake an old one", "owner.go", "_, resources, _ := c.plan(c.n.id, i.Call)\n", "var resources []string\n", "TestNewOrderDoesNotOvertake"},
	{"a former holder hears the others first", "tasks.go", "|| !c.early() {", "|| true {", "TestFormerHolderHears|TestTaskGoesOn"},
	{"a task given now does not wait", "tasks.go", "if strings.Contains(last.order, \"/\"+c.own.Launch+\"/\") || !c.early() {", "if !strings.Contains(last.order, \"\") || !c.early() {", "TestTaskGoesOn"},
	{"members behind others are asked", "contour.go", "\t\tc.inquire()\n", "", "TestNewOrderDoes"},
	{"what they have of this device counts", "owner.go", "err == nil && h.Author == c.n.id &&", "err == nil && h.V == 0 &&", "TestOrderThatComesBeforeItsAnswerThrough"},
	{"only the own signature proves a loss", "owner.go", "err == nil && h.Author == c.n.id &&", "(err == nil || h.Author != \"\") &&", "TestFalseClaims"},
	{"a beat of an earlier start does not count", "node.go", "\t\t\tn.first = n.beat\n\t\t\tclear(", "\t\t\tclear(", "TestOldOrderStays"},
	{"a step known only by its answer is waited for", "act.go", "a.Task != \"\" && c.untold(a.Task)", "false", "TestStepKnownOnlyByItsAnswer"},
	{"but not for ever", "tasks.go", "if time.Since(since) <= 2*c.n.o.Patience {", "if true {", "TestStepWhoseOrder"},
	{"only a device itself says that it lives", "node.go", "(signed{beatText(contour, beat), sig}).verify(beatContext, id) != nil", "false", "TestNobodySpeaks"},
	{"the others are believed until the first signature", "node.go", "case mine, beat <= p.beat, p.sig != nil && id != l.peer:", "case mine, beat <= p.beat:", "TestNobodySpeaks"},
	{"a long message is a sign of life", "link.go", "l.n.hearing(l)", "_ = l", "TestSlowLine"},
	{"an answer belongs to its request", "link.go", "if m.Req == id || m.Req == \"\" {", "if id != \"\" {", "TestAnswerBelongs"},
	{"what a person gave up stays given up", "contour.go", ", c.mark.Given[launch])", ")", "TestLostRecordsStop"},
	{"a failed write is taken back", "contour.go", "return errors.Join(err, c.j.undo(c.own, before))", "_ = before\n\t\tc.project(h, r)\n\t\treturn err", "TestOrderThatDidNot"},
	{"a device fills only its share", "contour.go", "c.j.full(id.Author, c.n.o.quota)", "false", "TestShareOf"},
	{"who cannot read writes nothing", "contour.go", "!c.m.could(h.Author, RightRead, h.Epoch)", "false", "TestRecordOfADevice"},
	{"who joins decides who acts there", "join.go", "n.startContour(m, keys, nil, accept)", "n.startContour(m, keys, nil, true)", "TestJoiningDevice"},
	{"an old key number brings no right back", "members.go", "s.from <= w.era || s.cut != nil && w.seq > s.cut[w.launch]", "s.from <= w.era", "TestOldKey|TestLateRecords"},
	{"an answer needs somebody who could act", "tasks.go", "if i.known || !c.vouched(i, task) {", "if i.known {", "TestAnswersOfAReader"},
	{"a carrier gets the orders that count", "tasks.go", "return !r.c.counts(i.at)", "return false", "TestCarrierGets"},
	{"the last claim is not answered", "tasks.go", "if last.Epoch >= maxEpochs {", "if false {", "TestLastPossibleClaim"},
	{"a step forward undoes nothing", "owner.go", "\tfrom := len(log)\n", "\tfrom := 0\n", "TestUpdateByHand"},
	{"the first step knows what was before it", "owner.go", "\t\t\tl.Was = before[r]\n", "\t\t\t_ = before\n", "TestRollbackIsNoticed"},
	{"a keeper stays while others need it", "join.go", "if needed {", "if needed && false {", "TestKeeperDoes"},
	{"a stranger's list is no warning", "contour.go", "if _, member := c.m.Active[from]; member {", "if _, member := c.m.Active[from]; member || true {", "TestListOfARemoved"},
	{"rights come before the tools", "owner.go", "if text := c.forbidden(i); text != \"\" {", "if text := c.forbidden(i); text != \"\" && c.v != nil && false {", ""},
}

// TestMutants runs the suite once per missing rule. It takes minutes, so it is
// started by hand: PLEXUS_MUTANTS=1 go test -run TestMutants ./plexus
func TestMutants(t *testing.T) {
	if os.Getenv("PLEXUS_MUTANTS") == "" {
		t.Skip("set PLEXUS_MUTANTS=1")
	}
	for _, m := range mutants {
		t.Run(strings.ReplaceAll(m.name, " ", "-"), func(t *testing.T) {
			path, err := filepath.Abs(m.file)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(raw), m.rule) != 1 {
				t.Fatalf("%s does not contain the rule once", m.file)
			}
			dir := t.TempDir()
			changed, overlay := filepath.Join(dir, m.file), filepath.Join(dir, "overlay.json")
			if err := os.WriteFile(changed, []byte(strings.Replace(string(raw), m.rule, m.without, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			list, _ := json.Marshal(map[string]any{"Replace": map[string]string{path: changed}})
			if err := os.WriteFile(overlay, list, 0o600); err != nil {
				t.Fatal(err)
			}
			tests := m.tests
			if tests == "" {
				tests = "."
			}
			cmd := exec.Command("go", "test", "-count=1", "-failfast", "-parallel=4", "-timeout=3m", "-overlay", overlay, "-run", tests, ".")
			cmd.Env = append(os.Environ(), "PLEXUS_MUTANTS=")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("no test notices that the rule is missing\n%s", out)
			}
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "build failed") {
					t.Fatalf("the change does not compile\n%s", out)
				}
				if strings.Contains(line, "_test.go:") {
					t.Log(strings.TrimSpace(line))
					break
				}
			}
		})
	}
}
