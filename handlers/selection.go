package handlers

import (
	"errors"
	"strings"
)

var (
	errUnknownStation   = errors.New("slgo: no advertised station matches the request")
	errAmbiguousStation = errors.New("slgo: station request matches more than one advertised station")
	errNoStreams        = errors.New("slgo: no advertised stream matches the selectors")
)

// matchStation returns the single advertised station matching the STATION
// arguments. Codes are case-insensitive; ? and * are wildcards.
func matchStation(stations []SeedLinkStation, station, network string) (SeedLinkStation, error) {
	var found []SeedLinkStation
	for _, s := range stations {
		if matchCode(station, s.Station) && matchCode(network, s.Network) {
			found = append(found, s)
		}
	}
	switch len(found) {
	case 0:
		return SeedLinkStation{}, errUnknownStation
	case 1:
		return found[0], nil
	default:
		return SeedLinkStation{}, errAmbiguousStation
	}
}

// resolveSelection binds the client to an advertised station and expands its
// selectors into concrete streams, so records always carry the identity the
// provider advertises. Providers advertising no stations keep the legacy
// behavior of trusting the negotiated values.
func resolveSelection(c *SeedLinkClient, provider SeedLinkProvider) error {
	stations := provider.GetStations()
	if len(stations) == 0 {
		return nil
	}
	if c.Station == "" {
		// Uni-station mode: no STATION command was sent.
		station, err := matchStation(stations, "*", "*")
		if err != nil {
			return err
		}
		c.Station, c.Network = station.Station, station.Network
	}

	var streams []SeedLinkStream
	for _, s := range provider.GetStreams() {
		if strings.EqualFold(s.Station, c.Station) {
			streams = append(streams, s)
		}
	}
	if len(streams) == 0 {
		return nil
	}

	var include, exclude []SeedLinkChannel
	for _, selector := range c.Channels {
		if name, negated := strings.CutPrefix(selector.ChannelName, "!"); negated {
			selector.ChannelName = name
			exclude = append(exclude, selector)
		} else {
			include = append(include, selector)
		}
	}
	matches := func(selectors []SeedLinkChannel, s SeedLinkStream) bool {
		for _, sel := range selectors {
			if matchLocation(sel.Location, s.Location) && matchCode(sel.ChannelName, s.SeedName) &&
				(sel.ChannelType == "" || matchCode(sel.ChannelType, s.Type)) {
				return true
			}
		}
		return false
	}

	var resolved []SeedLinkChannel
	seen := make(map[string]bool)
	for _, s := range streams {
		if (len(include) > 0 && !matches(include, s)) || matches(exclude, s) {
			continue
		}
		key := s.Location + "." + s.SeedName + "." + s.Type
		if seen[key] {
			continue
		}
		seen[key] = true
		resolved = append(resolved, SeedLinkChannel{ChannelName: s.SeedName, ChannelType: s.Type, Location: s.Location})
	}
	if len(resolved) == 0 {
		return errNoStreams
	}
	c.Channels = resolved
	return nil
}

// locationOf returns the advertised location of a resolved channel, falling
// back to the negotiated client location for legacy providers.
func locationOf(c *SeedLinkClient, channel string) string {
	for _, ch := range c.Channels {
		if ch.ChannelName == channel && ch.Location != "" && !strings.ContainsAny(ch.Location, "?*-") {
			return ch.Location
		}
	}
	return c.Location
}

// matchLocation treats an empty pattern as any location and - as a blank.
func matchLocation(pattern, value string) bool {
	if pattern == "" {
		return true
	}
	value = strings.TrimSpace(value)
	if strings.Trim(pattern, "-") == "" {
		return value == ""
	}
	return matchCode(strings.ReplaceAll(pattern, "-", " "), value)
}

// matchCode reports whether value matches pattern case-insensitively, where
// ? matches one character and * matches any run of characters.
func matchCode(pattern, value string) bool {
	pattern, value = strings.ToUpper(pattern), strings.ToUpper(value)
	p, v, star, mark := 0, 0, -1, 0
	for v < len(value) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == value[v]):
			p++
			v++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, v
			p++
		case star >= 0:
			p = star + 1
			mark++
			v = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
