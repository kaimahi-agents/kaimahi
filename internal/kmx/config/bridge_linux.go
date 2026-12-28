package config

import (
	"os"
	"syscall"
)

func bridgeRootOwned(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st != nil && st.Uid == 0
}
