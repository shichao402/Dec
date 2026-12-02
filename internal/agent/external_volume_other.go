//go:build !windows

package agent

import "os"

func localProjectVolume(string) bool    { return true }
func isProjectReparse(os.FileInfo) bool { return false }
