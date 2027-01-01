//go:build darwin && !cgo

package proc

func responsiblePID(int) int { return -1 }
