// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !linux

package harnessenv

const pathFallbackRunsCommand = true

var platformPathFallback = psPathFallback
