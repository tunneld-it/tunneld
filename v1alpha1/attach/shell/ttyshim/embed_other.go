// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build !linux || !(amd64 || arm64)

package ttyshim

var object, terminfo []byte
