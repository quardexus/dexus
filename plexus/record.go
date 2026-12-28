// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	recordContext = "plexus.record.v1"
	// maxBodyBytes bounds one record; larger content travels as blobs.
	maxBodyBytes = 256 << 10
)

// feedID names one start of one node. Every start opens a new feed, so a node
// restored from a backup never writes a second record under an old number.
type feedID struct {
	Author NodeID
	Launch string
}

func (f feedID) String() string { return string(f.Author) + "/" + f.Launch }

func parseFeedID(s string) (feedID, error) {
	author, launch, ok := strings.Cut(s, "/")
	id := feedID{NodeID(author), launch}
	if _, err := id.Author.Key(); err != nil || !ok || !validLaunch(launch) {
		return feedID{}, errors.New("plexus: not a feed id")
	}
	return id, nil
}

func validLaunch(s string) bool {
	if len(s) != 21 || s[0] != 'l' {
		return false
	}
	return strings.Trim(s[1:], "0123456789abcdef") == ""
}

// header is the signed part of a record. It says nothing about the content, so
// a carrier without the contour key can check and pass records on.
type header struct {
	V       int    `json:"v"`
	Contour string `json:"c"`
	Author  NodeID `json:"a"`
	Launch  string `json:"l"`
	Seq     uint64 `json:"n"`
	Prev    string `json:"p,omitempty"`
	Start   uint64 `json:"f"` // which start of the author this is as far as he remembers: it orders his feeds
	Epoch   uint32 `json:"e"`
	At      int64  `json:"t"` // for display only, never for order
	Sum     string `json:"h"` // SHA-256 of the sealed body
}

func (h header) feed() feedID { return feedID{h.Author, h.Launch} }

// place orders the records: those of one author as he wrote them.
func (h header) place() string {
	return fmt.Sprintf("%020d/%020d/%s/%s", h.Start, h.Seq, h.Launch, h.Author)
}

// record is a header, its signature and the sealed body.
type record struct {
	Head signed `json:"h"`
	Body []byte `json:"b"`
}

type body struct {
	Kind string          `json:"k"`
	Data json.RawMessage `json:"d"`
}

func sumOf(data []byte) string {
	sum := sha256.Sum256(data)
	return b64.EncodeToString(sum[:])
}

func bodyAAD(h header) []byte {
	return fmt.Appendf(nil, "%s\n%s\n%s\n%d", h.Contour, h.Author, h.Launch, h.Seq)
}

// encode is json.Marshal without the escapes meant for web pages: they make
// six bytes of one.
func encode(v any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), err
}

// encodeBody returns the content of a record, if it fits into one.
func encodeBody(kind string, data any) ([]byte, error) {
	raw, err := encode(data)
	if err != nil {
		return nil, err
	}
	plain, err := encode(body{kind, raw})
	if err == nil && len(plain) > maxBodyBytes {
		err = fmt.Errorf("plexus: a %s record of %d bytes is over the limit of %d", kind, len(plain), maxBodyBytes)
	}
	return plain, err
}

// newRecord seals and signs the next record of the author's own feed.
func newRecord(s Signer, h header, key []byte, kind string, data any) (record, error) {
	plain, err := encodeBody(kind, data)
	if err != nil {
		return record{}, err
	}
	sealed, err := sealWith(key, plain, bodyAAD(h))
	if err != nil {
		return record{}, err
	}
	h.Sum = sumOf(sealed)
	head, err := json.Marshal(h)
	if err != nil {
		return record{}, err
	}
	doc, err := signRaw(s, recordContext, head)
	return record{Head: doc, Body: sealed}, err
}

// readHeader verifies the signed part alone. It proves that its author wrote a
// record in this place.
func readHeader(doc signed, contour string) (header, error) {
	var h header
	if len(doc.Raw) > 4<<10 || json.Unmarshal(doc.Raw, &h) != nil || h.V != 1 {
		return h, errors.New("plexus: unreadable record")
	}
	if h.Contour != contour || h.Seq == 0 || !validLaunch(h.Launch) || (h.Seq == 1) != (h.Prev == "") {
		return h, errors.New("plexus: misplaced record")
	}
	return h, doc.verify(recordContext, h.Author)
}

// check verifies a record on its own: signature, limits and body hash.
func (r record) check(contour string) (header, error) {
	h, err := readHeader(r.Head, contour)
	switch {
	case err != nil:
		return h, err
	case len(r.Body) > maxBodyBytes+64:
		return h, errors.New("plexus: unreadable record")
	case sumOf(r.Body) != h.Sum:
		return h, errors.New("plexus: the record body does not match its hash")
	}
	return h, nil
}

func (r record) size() int { return len(r.Body) + len(r.Head.Raw) }

func (r record) open(h header, key []byte) (body, error) {
	var b body
	plain, err := openWith(key, r.Body, bodyAAD(h))
	if err != nil {
		return b, err
	}
	return b, json.Unmarshal(plain, &b)
}
