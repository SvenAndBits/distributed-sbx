package stats

import (
	"bufio"
	"bytes"
	"fmt"
	"slices"
	"strconv"
)

// withCwds fills each port's Cwd from the holding process's working
// directory, read once per holder by read. A holder read leaves out keeps an
// empty Cwd.
func withCwds(ports []Port, read func(pids []int) (map[int]string, error)) ([]Port, error) {
	if len(ports) == 0 {
		return ports, nil
	}
	holders := make([]int, 0, len(ports))
	for _, one := range ports {
		if !slices.Contains(holders, one.PID) {
			holders = append(holders, one.PID)
		}
	}
	cwds, err := read(holders)
	if err != nil {
		return nil, err
	}
	for i := range ports {
		ports[i].Cwd = cwds[ports[i].PID]
	}

	return ports, nil
}

// lsofCwds reads `lsof -a -d cwd -Fpn` output: a `p<pid>` line opens a
// process, and the `n<path>` after it is that process's working directory.
// Every other field lsof prints (the `f` descriptor it always selects) is
// skipped.
func lsofCwds(out []byte) (map[int]string, error) {
	cwds := map[int]string{}
	pid := 0
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		line := lines.Text()
		if line == "" {
			continue
		}
		switch field, value := line[0], line[1:]; field {
		case 'p':
			var err error
			pid, err = strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("lsof named a process %q, which is not a pid", value)
			}
		case 'n':
			if pid > 0 {
				cwds[pid] = value
			}
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("read lsof: %w", err)
	}

	return cwds, nil
}
