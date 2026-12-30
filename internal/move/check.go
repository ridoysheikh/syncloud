package move

import "strings"

// Facts are what a move checks before it starts, and again before it stops
// anything.
type Facts struct {
	// Standby is why this controller writes nothing outside ("" when it does).
	Standby    string
	Recovering bool
	// Offline nodes are not connected; Outdated ones cannot follow the
	// controller to its new address.
	Offline, Outdated []string
	// AtRisk are the things that are not backed up, with the reason.
	AtRisk []string
	// Busy is work under way that a move would cut off.
	Busy []string
	// Controllers are the standbys and witnesses.
	Controllers []string
	Databases   []Database
}

// Report is what stands in the way, and what a person should know.
type Report struct {
	Problems []string `json:"problems"`
	Warnings []string `json:"warnings"`
}

// Evaluate judges whether a move can start.
func Evaluate(f Facts) Report {
	r := Report{Problems: []string{}, Warnings: []string{}}
	add := func(s string) { r.Problems = append(r.Problems, s) }
	if f.Standby != "" {
		add("this controller is on standby: " + f.Standby)
	}
	if f.Recovering {
		add("a recovery is running: let it finish first")
	}
	if len(f.Controllers) > 0 {
		add("remove the standby controllers and witnesses first under Settings → Controllers, and add them again after the move: " + strings.Join(f.Controllers, ", "))
	}
	for _, n := range f.Offline {
		add("server " + n + " is not connected")
	}
	for _, n := range f.Outdated {
		add("the agent on " + n + " is too old to follow the controller: upgrade it under Settings → Updates")
	}
	for _, x := range f.AtRisk {
		add("not backed up: " + x)
	}
	for _, x := range f.Busy {
		add(x + " is under way: wait for it to finish")
	}
	for _, d := range f.Databases {
		switch {
		case d.Cache && d.Here:
			r.Warnings = append(r.Warnings, "database "+d.Name+" keeps nothing on disk: it starts empty on the new server")
		case !d.Cache && d.Health != "healthy":
			add("database " + d.Name + " is " + d.Health)
		case !d.Cache && d.Here && !d.CanSwitch && !d.BackedUp:
			add("database " + d.Name + " has no backups: its data could not move")
		}
	}
	return r
}
