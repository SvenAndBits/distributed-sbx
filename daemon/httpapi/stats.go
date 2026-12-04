package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/stats"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// statsInterval is how often the stats stream sends a reading.
//
// Two seconds is what an operator watching a build wants and what a machine
// being asked about can afford: a host sample is a read of every process's
// counters plus the descriptors of the topic's own, and a guest sample is an
// exec inside a VM. Faster would make the second of those a load of its own;
// slower and a process that lived for four seconds never appeared at all.
const statsInterval = 2 * time.Second

// topicStats streams one topic's processes, listening ports, cpu and memory as
// server-sent events: one `stats` event, carrying one whole protocol.TopicStats,
// every statsInterval. GET /topics/{topicId}/stats?dir=
//
// dir is the topic's directory, which a listening port's working directory
// is reported relative to.
//
// The stream has no end event and never will. Every number in it is a rate or
// a reading, both of which stop meaning anything the moment nobody is
// sampling, so there is no state to finish reporting: the stream lives exactly
// as long as the request context, and any end a client sees is the node going
// away or a connection cut. That is what its client retries on.
//
// The first reading is taken before the response starts, so a topic this node
// cannot sample refuses with a status and a sentence rather than an empty
// stream — and the status says whether waiting would help. A topic whose VM is not running is 409: that is a state, and starting the topic
// changes it. One whose VM predates the verb is 410: its layer is fixed for
// the VM's life, so no retry will ever succeed and the client stops rather
// than reconnecting forever. Events start with the second reading, because a
// cpu figure is a difference between two of them.
func (s *Server) topicStats(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.fail(w, http.StatusInternalServerError, errors.New("this server cannot stream"))
		return
	}

	source, err := s.Node.TopicStats(r.PathValue("topicId"), r.URL.Query().Get("dir"))
	if err != nil {
		s.failFrom(w, err)
		return
	}

	previous, err := source.Sample(r.Context())
	if err != nil {
		s.failFrom(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(statsInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}

		current, err := source.Sample(r.Context())
		if err != nil {
			// The status line went out long ago, so there is nowhere to put
			// this but the log and the end of the stream. A sandbox that
			// stopped while it was being watched is the ordinary case, and the
			// client's reconnect is what turns it back into an answer.
			if r.Context().Err() == nil {
				s.log().Debug("a topic's stats stream ended early",
					"topic", r.PathValue("topicId"), "err", err)
			}

			return
		}

		if !s.writeStats(w, reading(previous, current)) {
			return
		}
		flusher.Flush()
		previous = current
	}
}

// reading turns two samples into the event that goes on the wire: the rates
// between them, and the later one's processes and ports.
func reading(previous, current stats.Snapshot) protocol.TopicStats {
	rates := make(map[int]float64, len(current.Processes))
	total := 0.0
	for _, rate := range stats.Rates(previous, current) {
		rates[rate.PID] = rate.Percent
		total += rate.Percent
	}

	commands := make(map[int]string, len(current.Processes))
	resident := int64(0)
	processes := make([]protocol.TopicProcess, 0, len(current.Processes))
	for _, one := range current.Processes {
		commands[one.PID] = one.Command
		resident += one.Resident
		processes = append(processes, protocol.TopicProcess{
			PID: one.PID, PPID: one.PPID,
			CPU:      rates[one.PID],
			Resident: one.Resident,
			Elapsed:  int64(current.At.Sub(one.Started).Round(time.Second).Seconds()),
			Command:  one.Command,
		})
	}

	ports := make([]protocol.TopicPort, 0, len(current.Ports))
	for _, one := range current.Ports {
		ports = append(ports, protocol.TopicPort{
			Port: one.Port, Protocol: one.Protocol, Address: one.Address,
			PID: one.PID, Command: commands[one.PID],
			Cwd: one.Cwd, Container: one.Container,
		})
	}

	return protocol.TopicStats{
		At:        current.At,
		CPU:       total,
		Memory:    protocol.TopicMemory{Resident: resident, Total: current.Memory},
		Processes: processes,
		Ports:     ports,
	}
}

// writeStats frames one reading as an SSE event, and says whether the client
// is still there. A write that fails is a client that left; the request
// context reports the same thing on its next turn, and this is simply the one
// that noticed first.
//
// A reading that will not marshal is not that, and is not silent: it is this
// daemon's own bug, and it ends the stream with a line in the log rather than
// looking like a watcher who walked away.
func (s *Server) writeStats(w http.ResponseWriter, snapshot protocol.TopicStats) bool {
	data, err := json.Marshal(snapshot)
	if err != nil {
		s.log().Error("a topic's stats reading could not be encoded", "err", err)

		return false
	}
	_, err = fmt.Fprintf(w, "event: stats\ndata: %s\n\n", data)

	return err == nil
}
