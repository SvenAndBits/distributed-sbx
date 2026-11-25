package oauthgrant

import "syscall"

func statDevice(stat *syscall.Stat_t) uint64 {
	return uint64(stat.Dev)
}
