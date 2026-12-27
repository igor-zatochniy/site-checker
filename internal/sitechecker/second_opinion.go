package sitechecker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// A site can be fine and still refuse this one server, or the network between
// them can have a problem. Before people get a message, the program asks other
// countries. If the site opens there and still not here, it is not down.

const (
	secondOpinionTimeout = 20 * time.Second
	// The result must reach the storage before the lease of the check ends.
	secondOpinionMargin  = 30 * time.Second
	secondOpinionsAtOnce = 4

	onlyHereAge = 5 * time.Minute
	// An old answer is better than an outage that is none.
	onlyHereLongest   = 30 * time.Minute
	downEverywhereAge = 15 * time.Minute
)

type placeVerdict int

const (
	placesUnknown placeVerdict = iota
	placesDown
	placesFine
)

// opinionMemory is what other places said about one site that fails here.
type opinionMemory struct {
	url      string
	failures int
	verdict  placeVerdict
	askedAt  time.Time
	places   []PlaceAnswer
}

type placesAsker interface {
	Ask(ctx context.Context, address string, expectedStatus int, timeout time.Duration) ([]PlaceAnswer, error)
}

// SecondOpinion weighs a failed check against what other places see.
type SecondOpinion struct {
	places placesAsker
	logger *slog.Logger
	slots  chan struct{}

	mu    sync.Mutex
	sites map[string]opinionMemory
}

func NewSecondOpinion(places placesAsker, logger *slog.Logger) *SecondOpinion {
	return &SecondOpinion{places: places, logger: logger, slots: make(chan struct{}, secondOpinionsAtOnce), sites: make(map[string]opinionMemory)}
}

// weigh returns the result that goes into the history. Threshold is the number
// of failures that make an outage, and left is how long the check may still
// take. Again repeats the check from here.
func (o *SecondOpinion) weigh(ctx context.Context, monitor Monitor, result CheckResult, threshold int, left time.Duration, again func(context.Context) CheckResult) CheckResult {
	if o == nil {
		return result
	}
	if result.Healthy || result.Error == errExpectedTextMissing || !canAskOtherPlaces(monitor.URL) {
		// A page without its text came through, so the network is fine.
		o.forget(monitor.ID)
		return result
	}
	memory := o.recall(monitor)
	age := time.Since(memory.askedAt)
	switch {
	case memory.verdict == placesFine && age < onlyHereAge:
		return seenElsewhere(result, memory.places)
	case memory.verdict != placesFine && !memory.askedAt.IsZero() && age < downEverywhereAge && memory.failures != threshold:
		return result
	}
	unasked := result
	if memory.verdict == placesFine && age < onlyHereLongest {
		unasked = seenElsewhere(result, memory.places)
	}
	timeout := time.Duration(monitor.TimeoutSeconds) * time.Second
	if left < secondOpinionTimeout+timeout+secondOpinionMargin {
		return unasked
	}
	select {
	case o.slots <- struct{}{}:
		defer func() { <-o.slots }()
	default:
		return unasked // enough questions for now, the next check asks
	}

	askCtx, cancel := context.WithTimeout(ctx, secondOpinionTimeout)
	places, err := o.places.Ask(askCtx, monitor.URL, monitor.ExpectedStatus, timeout)
	cancel()
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, errPlacesQuiet) {
			o.logger.Info("Other places could not check a site", "monitor_id", monitor.ID, "error", err)
		}
		return unasked
	}
	places = decisiveAnswers(places, result)
	memory.verdict, memory.askedAt, memory.places = verdictOf(places), time.Now(), places
	if memory.verdict != placesFine {
		o.remember(monitor.ID, memory)
		result.Places = places
		return result
	}
	againCtx, cancel := context.WithTimeout(ctx, timeout)
	second := again(againCtx)
	cancel()
	if second.Healthy || ctx.Err() != nil {
		// It was a short glitch of the site, and it counts as before.
		return result
	}
	o.remember(monitor.ID, memory)
	o.logger.Info("A site opens in other places but not from here", "monitor_id", monitor.ID, "error", result.Error)
	return seenElsewhere(second, places)
}

// decisiveAnswers leaves out the places that the site turned away, unless it
// answers this program in the same way.
func decisiveAnswers(places []PlaceAnswer, here CheckResult) []PlaceAnswer {
	var decisive []PlaceAnswer
	for _, place := range places {
		if !place.Refused || (place.Error == here.Error && place.Error != errRobotCheck) {
			decisive = append(decisive, place)
		}
	}
	return decisive
}

func verdictOf(places []PlaceAnswer) placeVerdict {
	fine := 0
	for _, place := range places {
		if place.OK {
			fine++
		}
	}
	switch {
	case len(places) == 0:
		return placesUnknown
	case len(places) > 1 && fine*2 > len(places):
		return placesFine
	default:
		return placesDown
	}
}

// seenElsewhere turns a failure from here into the answer that the others got.
func seenElsewhere(result CheckResult, places []PlaceAnswer) CheckResult {
	var latencies []int64
	statusCode := 0
	for _, place := range places {
		if place.OK {
			latencies = append(latencies, place.LatencyMS)
			statusCode = place.StatusCode
		}
	}
	slices.Sort(latencies)
	seen := result
	seen.Healthy, seen.Elsewhere, seen.ErrorHere, seen.Error = true, true, result.Error, ""
	seen.StatusCode, seen.Duration = statusCode, time.Duration(latencies[len(latencies)/2])*time.Millisecond
	seen.Places, seen.Certificate = places, SiteCertificate{}
	return seen
}

func (o *SecondOpinion) recall(monitor Monitor) opinionMemory {
	o.mu.Lock()
	defer o.mu.Unlock()
	memory := o.sites[monitor.ID]
	if memory.url != monitor.URL {
		memory = opinionMemory{url: monitor.URL}
	}
	memory.failures++
	o.sites[monitor.ID] = memory
	return memory
}

func (o *SecondOpinion) remember(id string, memory opinionMemory) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sites[id] = memory
}

func (o *SecondOpinion) forget(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.sites, id)
}
