// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package plexus joins devices into groups that work without a server.
//
// Nodes form contours: encrypted groups with their own members, keys and
// journal. Only the list of members has a keeper, one of the devices; if it is
// lost before it handed the list over, nobody can be let in or removed. For all
// else a contour has no central node and never votes:
//
//   - every node writes only its own feed of signed records, and nodes send
//     each other the records the other side misses, so equal sets of records
//     give an equal picture everywhere;
//   - a task is carried by the node that holds its baton; when the holder is
//     gone, another node goes on from the last saved step, and orders nothing
//     while it has an answer to an order that has not reached it yet;
//   - a resource is changed only by the node it lives on. An intent names the
//     last receipt of every resource it changes. If that receipt is no longer
//     the last one, or the resource differs from it, nothing is executed and
//     the author gets the news instead;
//   - a node that lost records first gets them back from the others. What
//     nobody remembers is in doubt: a person or the resource itself tells
//     whether it was done, and it is never simply done again;
//   - a node that has just started may not know what it lost, so it hears out
//     everyone it can reach before it does what was ordered earlier.
package plexus
