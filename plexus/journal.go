// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// journal keeps the feeds of one contour, one append-only file each.
type journal struct {
	dir   string
	feeds map[feedID]*feed
	dirty map[*feed]bool
	open  []*feed // files kept open, the last used at the end
	log   func(string, ...any)
	fail  func() error // tests: the disk refuses
}

const (
	maxOpenFeeds   = 16
	maxRecentBytes = 256 << 10
	maxAuthorBytes = 1 << 30
	maxAuthorFeeds = 1 << 15
)

type feed struct {
	id   feedID
	path string
	file *os.File
	at   []int64 // where each record starts
	end  int64
	last string // hash of the last record

	recent []record // the newest records: neighbours ask for them right away
	size   int
}

func (f *feed) length() uint64 { return uint64(len(f.at)) }

func feedPath(dir string, id feedID) string {
	sum := sha256.Sum256([]byte(id.String()))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".log")
}

// openJournal reads every feed and hands each record to visit. Signatures were
// checked when the records arrived. A torn or damaged tail is cut off: it was
// never acknowledged, or the neighbours give it back.
func openJournal(dir, contour string, log func(string, ...any), visit func(header, record)) (*journal, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	j := &journal{dir: dir, feeds: map[feedID]*feed{}, dirty: map[*feed]bool{}, log: log}
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if name.IsDir() || !strings.HasSuffix(name.Name(), ".log") {
			continue
		}
		if err := j.load(filepath.Join(dir, name.Name()), contour, visit); err != nil {
			return nil, err
		}
	}
	return j, nil
}

func (j *journal) load(path, contour string, visit func(header, record)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	f, damaged := &feed{path: path}, false
	in := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := in.ReadBytes('\n')
		if err == io.EOF {
			break // a line without its end was not acknowledged
		}
		var r record
		var h header
		if damaged = err != nil || json.Unmarshal(line, &r) != nil || json.Unmarshal(r.Head.Raw, &h) != nil || h.Contour != contour ||
			h.Seq != f.length()+1 || h.Prev != f.last || sumOf(r.Body) != h.Sum || f.length() > 0 && f.id != h.feed(); damaged {
			break
		}
		f.id = h.feed()
		f.at, f.last = append(f.at, f.end), r.Head.hash()
		f.end += int64(len(line))
		visit(h, r)
	}
	info, err := file.Stat()
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if damaged { // what follows may be whole and may exist nowhere else
		kept := fmt.Sprintf("%s.%d.damaged", path, time.Now().UnixNano())
		j.log("plexus: a feed is damaged after its record %d; the file is kept as %s", f.length(), kept)
		if err := errors.Join(os.Rename(path, kept), copyStart(kept, path, f.end)); err != nil {
			return err
		}
	} else if info.Size() > f.end {
		if err := os.Truncate(path, f.end); err != nil {
			return err
		}
	}
	if f.length() == 0 {
		if err := os.Remove(path); err != nil {
			j.log("plexus: an empty feed is not removed: %v", err)
		}
		return nil
	}
	j.feeds[f.id] = f
	return nil
}

func copyStart(from, to string, size int64) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(target, source, size)
	return errors.Join(err, target.Sync(), target.Close())
}

func (j *journal) length(id feedID) uint64 {
	if f := j.feeds[id]; f != nil {
		return f.length()
	}
	return 0
}

func (j *journal) last(id feedID) string {
	if f := j.feeds[id]; f != nil {
		return f.last
	}
	return ""
}

func (j *journal) heads() map[feedID]uint64 {
	out := make(map[feedID]uint64, len(j.feeds))
	for id, f := range j.feeds {
		out[id] = f.length()
	}
	return out
}

var (
	errOutOfOrder = errors.New("plexus: the record does not continue its feed")
	errForked     = errors.New("plexus: a device signed two different records under one number")
)

// append adds the next record of a feed. It is durable only after flush.
func (j *journal) append(h header, r record) error {
	id := h.feed()
	f := j.feeds[id]
	if f == nil {
		f = &feed{id: id, path: feedPath(j.dir, id)}
	}
	if h.Seq != f.length()+1 {
		return errOutOfOrder
	}
	if h.Prev != f.last {
		return errForked
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if j.fail != nil {
		if err := j.fail(); err != nil {
			return err
		}
	}
	if err := j.use(f); err != nil {
		return err
	}
	if _, err := f.file.Write(line); err != nil {
		// A partial line would hide everything written after it.
		return errors.Join(err, j.shut(f), f.cut())
	}
	f.recent = append(f.recent, r)
	for f.size += r.size(); f.size > maxRecentBytes && len(f.recent) > 1; f.recent = f.recent[1:] {
		f.size -= f.recent[0].size()
	}
	f.at, f.last = append(f.at, f.end), r.Head.hash()
	f.end += int64(len(line))
	j.feeds[id], j.dirty[f] = f, true
	return nil
}

// cut leaves only the records of the feed in its file.
func (f *feed) cut() error {
	if f.end == 0 {
		return os.Remove(f.path)
	}
	return os.Truncate(f.path, f.end)
}

// undo takes back what was appended to a feed since before, nil for a new one.
func (j *journal) undo(id feedID, before *feed) error {
	f := j.feeds[id]
	if f == nil {
		return nil
	}
	delete(j.dirty, f)
	err := j.shut(f)
	if before == nil {
		before = &feed{id: id, path: f.path}
		delete(j.feeds, id)
	}
	*f = *before
	f.file = nil
	return errors.Join(err, f.cut())
}

// full reports whether an author has used up its share of this disk.
func (j *journal) full(author NodeID, bytes int64) bool {
	count := 0
	for id, f := range j.feeds {
		if id.Author == author {
			count++
			bytes -= f.end
		}
	}
	return bytes < 0 || count >= maxAuthorFeeds
}

// use opens the file of a feed and closes the one unused for longest.
func (j *journal) use(f *feed) error {
	if at := slices.Index(j.open, f); at >= 0 {
		j.open = append(slices.Delete(j.open, at, at+1), f)
		return nil
	}
	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	f.file = file
	j.open = append(j.open, f)
	if len(j.open) > maxOpenFeeds {
		return j.shut(j.open[0])
	}
	return nil
}

// shut flushes and closes the file of a feed.
func (j *journal) shut(f *feed) error {
	at := slices.Index(j.open, f)
	if at < 0 {
		return nil
	}
	j.open = slices.Delete(j.open, at, at+1)
	var err error
	if j.dirty[f] {
		err = f.file.Sync()
		delete(j.dirty, f)
	}
	err = errors.Join(err, f.file.Close())
	f.file = nil
	return err
}

// flush makes everything appended so far survive a power loss.
func (j *journal) flush() error {
	var failed error
	for f := range j.dirty {
		failed = errors.Join(failed, j.sync(f))
	}
	return failed
}

func (j *journal) sync(f *feed) error {
	if !j.dirty[f] {
		return nil
	}
	if j.fail != nil {
		if err := j.fail(); err != nil {
			return err
		}
	}
	if err := f.file.Sync(); err != nil {
		return err
	}
	delete(j.dirty, f)
	return nil
}

// read returns records from..to of a feed, at least one, stopping at maxBytes
// or before one that cannot be read.
func (j *journal) read(id feedID, from, to uint64, maxBytes int) ([]record, error) {
	f := j.feeds[id]
	if f == nil || from == 0 || from > f.length() {
		return nil, nil
	}
	to = min(to, f.length())
	if first := f.length() - uint64(len(f.recent)) + 1; from >= first {
		var out []record
		for n, size := from, 0; n <= to; n++ {
			r := f.recent[n-first]
			if size += r.size(); size > maxBytes && len(out) > 0 {
				break
			}
			out = append(out, r)
		}
		return out, nil
	}
	file, err := os.Open(f.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out []record
	for n, size := from, 0; n <= to; n++ {
		end := f.end
		if n < f.length() {
			end = f.at[n]
		}
		line := make([]byte, end-f.at[n-1])
		if size += len(line); size > maxBytes && len(out) > 0 {
			break
		}
		var r record
		_, err := file.ReadAt(line, f.at[n-1])
		if err == nil {
			err = json.Unmarshal(line, &r)
		}
		if err != nil && len(out) > 0 {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("plexus: stored record %s/%d: %w", id.Author.Short(), n, err)
		}
		out = append(out, r)
	}
	return out, nil
}

func (j *journal) close() error {
	var failed error
	for len(j.open) > 0 {
		failed = errors.Join(failed, j.shut(j.open[0]))
	}
	return failed
}
