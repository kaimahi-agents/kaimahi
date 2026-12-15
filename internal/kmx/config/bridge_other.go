//go:build !linux

package config

import "os"

func bridgeRootOwned(os.FileInfo) bool { return false }
