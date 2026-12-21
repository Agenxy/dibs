// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/xml"
	"errors"
	"os"
)

// Packaging must fail closed on preview output, even if a build flag was
// omitted. Info.plist is generated XML; no native registry query is needed.
func requireProductionBundle(file string) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return errors.New("MCP bundle metadata must be regular XML under 1 MiB")
	}
	// #nosec G304 -- fixed Info.plist member under the release builder's helper directory.
	body, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var metadata struct {
		XMLName      xml.Name `xml:"plist"`
		Dictionaries []struct {
			Items []struct {
				XMLName xml.Name
				Text    string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal(body, &metadata); err != nil {
		return err
	}
	if len(metadata.Dictionaries) != 1 {
		return errors.New("MCP bundle requires one Info.plist dictionary")
	}
	items := metadata.Dictionaries[0].Items
	identities := 0
	for i, item := range items {
		if item.XMLName.Local != "key" || item.Text != "CFBundleIdentifier" {
			continue
		}
		if i+1 >= len(items) || items[i+1].XMLName.Local != "string" || items[i+1].Text != "org.agenxy.dibs" {
			return errors.New("MCP bundle requires production identity org.agenxy.dibs; preview builds must not ship")
		}
		identities++
	}
	if identities != 1 {
		return errors.New("MCP bundle requires exactly one production bundle identifier")
	}
	return nil
}
