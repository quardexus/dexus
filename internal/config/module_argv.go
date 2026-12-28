// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package config

import "gopkg.in/yaml.v3"

// MarshalYAML preserves the argv already supported by the reader/launcher.
// Losing it on save turns a path with spaces back into a split shell string.
func (m Module) MarshalYAML() (interface{}, error) {
	type plain Module
	var node yaml.Node
	if err := node.Encode(plain(m)); err != nil {
		return nil, err
	}
	if len(m.CommandArgs) > 0 {
		for index := 0; index < len(node.Content); index += 2 {
			if node.Content[index].Value == "command" {
				if err := node.Content[index+1].Encode(m.CommandArgs); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	return &node, nil
}
