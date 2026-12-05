//go:build !windows && !linux && !darwin

package sysinfo

func ProcessStart(pid int) int64 {
	rows, _ := Procs()
	p, _ := find(rows, pid)
	return p.Start
}

func ProcessGone(pid int, start int64) bool {
	rows, err := Procs()
	if err != nil {
		return false
	}
	p, ok := find(rows, pid)
	return !ok || (start != 0 && p.Start != 0 && start != p.Start)
}
