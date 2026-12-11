// Package simulation compares hypothetical single-GPU scheduling policies.
// Time is measured in virtual minutes. No cluster, clock or database is used.
package simulation

import (
	"fmt"
	"regexp"
	"slices"
)

type Pool struct {
	Model       string `json:"model"`
	Count       int    `json:"count"`
	HourlyCents int    `json:"hourly_cents"`
}

type Team struct {
	Name  string `json:"name"`
	Quota int    `json:"quota"`
}

type Job struct {
	Team       string `json:"team"`
	Model      string `json:"model,omitempty"`
	Arrival    int    `json:"arrival"`
	Duration   int    `json:"duration"`
	Priority   int    `json:"priority"`
	Checkpoint bool   `json:"checkpoint"`
}

type Outage struct {
	GPU   int `json:"gpu"`
	Start int `json:"start"`
	End   int `json:"end"`
}

type Scenario struct {
	Pools  []Pool  `json:"pools"`
	Teams  []Team  `json:"teams"`
	Jobs   []Job   `json:"jobs"`
	Outage *Outage `json:"outage,omitempty"`
	Budget int     `json:"budget_cents,omitempty"`
}

type Segment struct {
	GPU    int    `json:"gpu"`
	Job    int    `json:"job"`
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Reason string `json:"reason"`
}

type Result struct {
	Policy      string  `json:"policy"`
	End         int     `json:"end"`
	Completed   int     `json:"completed"`
	Preemptions int     `json:"preemptions"`
	GPUminutes  int     `json:"gpu_minutes"`
	Cost        float64 `json:"cost_usd"`
	// Wait is undefined when no jobs start.
	Wait     *float64  `json:"mean_first_wait_minutes"`
	Stop     string    `json:"stop"`
	Segments []Segment `json:"segments"`
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_ -]{0,23}$`)

func (s Scenario) validate() error {
	if len(s.Pools) < 1 || len(s.Pools) > 8 || len(s.Teams) < 1 || len(s.Teams) > 12 || len(s.Jobs) < 1 || len(s.Jobs) > 256 {
		return fmt.Errorf("provide 1–8 pools, 1–12 teams and 1–256 jobs")
	}
	capacity, quota := 0, 0
	models, teams := map[string]bool{}, map[string]bool{}
	for _, p := range s.Pools {
		if !identifier.MatchString(p.Model) || models[p.Model] || p.Count < 1 || p.Count > 64 || p.HourlyCents < 1 || p.HourlyCents > 100000 {
			return fmt.Errorf("each pool needs a unique model, 1–64 GPUs and an hourly rate of 1–100000 cents")
		}
		capacity += p.Count
		models[p.Model] = true
	}
	for _, t := range s.Teams {
		if !identifier.MatchString(t.Name) || teams[t.Name] || t.Quota < 1 || t.Quota > 64 {
			return fmt.Errorf("each team needs a unique name and a positive quota of up to 64")
		}
		quota += t.Quota
		teams[t.Name] = true
	}
	if capacity > 64 || quota > capacity {
		return fmt.Errorf("total quota cannot exceed capacity and capacity cannot exceed 64 GPUs")
	}
	for i, j := range s.Jobs {
		if !teams[j.Team] || j.Model != "" && !models[j.Model] || j.Duration < 1 || j.Duration > 1440 || j.Arrival < 0 || j.Arrival > 10080 || j.Priority < 0 || j.Priority > 3 {
			return fmt.Errorf("job %d needs a known team, compatible model, 1–1440 minutes, arrival in 0–10080 and priority in 0–3", i+1)
		}
	}
	if o := s.Outage; o != nil && (o.GPU < 0 || o.GPU >= capacity || o.Start < 0 || o.End <= o.Start || o.End > 10080) {
		return fmt.Errorf("outage requires a zero-based GPU index and an interval within 0–10080 minutes")
	}
	if s.Budget < 0 || s.Budget > 100000000 {
		return fmt.Errorf("budget must be 0–100000000 cents, with zero for unlimited")
	}
	return nil
}

// Compare replays exactly the same arrivals and hardware under each policy.
func Compare(s Scenario) ([]Result, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	var results []Result
	for _, policy := range []string{"strict", "borrow", "reclaim"} {
		results = append(results, s.run(policy))
	}
	return results, nil
}

type device struct {
	pool  Pool
	job   int // -1 if idle
	start int
}

type task struct {
	Job
	remaining int
	started   bool
	running   bool
}

type account struct{ quota, active, minutes int }

type scheduler struct {
	now      int
	devices  []device
	tasks    []task
	accounts map[string]*account
	outage   *Outage
	Result
}

func (s *scheduler) offline(g int) bool {
	o := s.outage
	return o != nil && o.GPU == g && o.Start <= s.now && s.now < o.End
}

func (s *scheduler) release(g int, reason string) {
	d := &s.devices[g]
	j := &s.tasks[d.job]
	if s.now > d.start {
		s.Segments = append(s.Segments, Segment{g, d.job, d.start, s.now, reason})
	}
	j.running = false
	s.accounts[j.Team].active--
	d.job = -1
}

// Lower numbered jobs break ties. Entitlement precedes priority, then
// historical GPU minutes normalised by quota and arrival order.
func (s *scheduler) before(i, k int) bool {
	a, b := s.tasks[i], s.tasks[k]
	x, y := s.accounts[a.Team], s.accounts[b.Team]
	if (x.active < x.quota) != (y.active < y.quota) {
		return x.active < x.quota
	}
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if x.minutes*y.quota != y.minutes*x.quota {
		return x.minutes*y.quota < y.minutes*x.quota
	}
	if a.Arrival != b.Arrival {
		return a.Arrival < b.Arrival
	}
	return i < k
}

func (s *scheduler) placement(j task) int {
	team := s.accounts[j.Team]
	if s.Policy == "strict" && team.active >= team.quota {
		return -1
	}
	idle, victim := -1, -1
	for g, d := range s.devices {
		if s.offline(g) || j.Model != "" && d.pool.Model != j.Model {
			continue
		}
		if d.job < 0 {
			if idle < 0 || d.pool.HourlyCents < s.devices[idle].pool.HourlyCents {
				idle = g
			}
			continue
		}
		if s.Policy != "reclaim" || team.active >= team.quota || d.start == s.now {
			continue
		}
		other := s.tasks[d.job]
		owner := s.accounts[other.Team]
		if owner.active > owner.quota && other.Checkpoint && other.Priority < j.Priority && (victim < 0 || other.Priority < s.tasks[s.devices[victim].job].Priority) {
			victim = g
		}
	}
	if idle >= 0 {
		return idle
	}
	return victim
}

func (s *scheduler) dispatch() (starts, wait int) {
	for {
		best, gpu := -1, -1
		for i, j := range s.tasks {
			if j.running || j.remaining == 0 || j.Arrival > s.now || best >= 0 && !s.before(i, best) {
				continue
			}
			if g := s.placement(j); g >= 0 {
				best, gpu = i, g
			}
		}
		if best < 0 {
			return
		}
		d := &s.devices[gpu]
		if d.job >= 0 {
			s.release(gpu, "preempted")
			s.Preemptions++
		}
		j := &s.tasks[best]
		if !j.started {
			starts++
			wait += s.now - j.Arrival
			j.started = true
		}
		j.running = true
		s.accounts[j.Team].active++
		d.job, d.start = best, s.now
	}
}

func (input Scenario) run(policy string) Result {
	s := scheduler{accounts: map[string]*account{}, outage: input.Outage, Result: Result{Policy: policy, Segments: []Segment{}, Stop: "complete"}}
	for _, t := range input.Teams {
		s.accounts[t.Name] = &account{quota: t.Quota}
	}
	for _, p := range input.Pools {
		for range p.Count {
			s.devices = append(s.devices, device{pool: p, job: -1})
		}
	}
	for _, j := range input.Jobs {
		s.tasks = append(s.tasks, task{Job: j, remaining: j.Duration})
	}
	// Accumulate integer cent-minutes, rounding only when presenting USD.
	var spend int64
	starts, wait := 0, 0
	for {
		for g, d := range s.devices {
			if d.job < 0 {
				continue
			}
			j := &s.tasks[d.job]
			if j.remaining == 0 {
				s.release(g, "completed")
				s.Completed++
			} else if s.offline(g) {
				s.release(g, "outage")
				if !j.Checkpoint {
					j.remaining = j.Duration
				}
			}
		}
		if s.Completed == len(s.tasks) {
			break
		}
		next := int(^uint(0) >> 1)
		for _, j := range s.tasks {
			if j.Arrival > s.now {
				next = min(next, j.Arrival)
			}
		}
		if o := s.outage; o != nil {
			if o.Start > s.now {
				next = min(next, o.Start)
			}
			if o.End > s.now {
				next = min(next, o.End)
			}
		}
		// If the budget cannot cover the next whole minute, do not count
		// zero-duration dispatches as starts or report phantom preemptions.
		prevSegments, prevPreempt := len(s.Segments), s.Preemptions
		var prior []device
		if input.Budget > 0 {
			prior = slices.Clone(s.devices)
		}
		count, w := s.dispatch()
		rate := 0
		for _, d := range s.devices {
			if d.job >= 0 {
				rate += d.pool.HourlyCents
				next = min(next, s.now+s.tasks[d.job].remaining)
			}
		}
		if rate > 0 && input.Budget > 0 {
			affordable := (int64(input.Budget)*60 - spend) / int64(rate)
			if affordable == 0 {
				s.Segments = s.Segments[:prevSegments]
				s.Preemptions = prevPreempt
				for g, d := range prior {
					if d.job >= 0 {
						s.Segments = append(s.Segments, Segment{g, d.job, d.start, s.now, "budget"})
					}
				}
				s.Stop = "budget"
				break
			}
			next = int(min(int64(next), int64(s.now)+affordable))
		}
		starts += count
		wait += w
		elapsed := next - s.now
		for _, d := range s.devices {
			if d.job >= 0 {
				j := &s.tasks[d.job]
				j.remaining -= elapsed
				s.accounts[j.Team].minutes += elapsed
				s.GPUminutes += elapsed
			}
		}
		spend += int64(elapsed) * int64(rate)
		s.now = next
	}
	s.End = s.now
	s.Cost = float64(spend) / 6000
	if starts > 0 {
		mean := float64(wait) / float64(starts)
		s.Wait = &mean
	}
	return s.Result
}
