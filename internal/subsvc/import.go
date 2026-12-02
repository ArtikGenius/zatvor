package subsvc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ArtikGenius/zatvor/internal/happ"
	"github.com/ArtikGenius/zatvor/internal/link"
	"github.com/ArtikGenius/zatvor/internal/profile"
	"github.com/ArtikGenius/zatvor/internal/subbody"
	"github.com/ArtikGenius/zatvor/internal/subfetch"
)

// ManualID is the ID of the one manual subscription: pasted links and JSON
// configs live there. It has no URL and is never fetched or scheduled.
const ManualID = "manual"

// ImportOptions are the request fields besides the pasted text.
type ImportOptions struct {
	// UA is the User-Agent for a subscription URL; empty means the default.
	UA string
	// Subscription names the target of a Happ routing profile.
	Subscription string
}

// ImportResult says what the pasted text was and what it changed. Kind is
// "subscription", "profiles" or "happ-routing".
type ImportResult struct {
	Kind         string
	Subscription profile.Subscription
	Diff         profile.Diff
}

// Import detects what text is and stores it. Detection order: http(s) URL,
// Happ routing link, JSON (Xray config or Happ routing profile), then share
// links (plain or base64). The text holds secrets: no error, log line or
// event ever contains any of it.
func (s *Service) Import(ctx context.Context, text string, o ImportOptions) (ImportResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return ImportResult{}, fail(CodeBadRequest, "there is nothing to import")
	}
	if isURLLine(text) {
		sub, diff, err := s.Add(ctx, text, o.UA)
		if err != nil {
			return ImportResult{}, err
		}
		return ImportResult{Kind: "subscription", Subscription: sub, Diff: diff}, nil
	}
	if strings.HasPrefix(strings.ToLower(text), "happ://") && !strings.ContainsAny(text, "\r\n") {
		if _, err := link.Parse(text); errors.Is(err, link.ErrEncrypted) {
			return ImportResult{}, fail(CodeEncryptedNotSupported, "encrypted Happ links are not supported")
		}
		p, err := happ.DecodeLink(text)
		if err != nil {
			return ImportResult{}, fail(CodeUnrecognized, "the text is not a Happ routing link")
		}
		return s.importHappRouting(p, o.Subscription)
	}
	if text[0] == '{' || text[0] == '[' {
		if p, ok := happRoutingJSON(text); ok {
			return s.importHappRouting(p, o.Subscription)
		}
	}
	body := subbody.Decode([]byte(text))
	switch body.Kind {
	case subbody.Clash:
		return ImportResult{}, fail(CodeClashNotSupported, "Clash configurations are not supported")
	case subbody.Encrypted:
		return ImportResult{}, fail(CodeEncryptedNotSupported, "encrypted subscriptions are not supported")
	case subbody.Links, subbody.XrayJSON:
		return s.importProfiles(body)
	}
	return ImportResult{}, fail(CodeUnrecognized, "the text is not a subscription URL, share links, an Xray config or a Happ routing profile")
}

func isURLLine(t string) bool {
	if strings.ContainsAny(t, " \t\r\n") {
		return false
	}
	l := strings.ToLower(t)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// happKeys are keys only a Happ routing profile has.
var happKeys = []string{"GlobalProxy", "RouteOrder", "DirectSites", "ProxySites", "BlockSites", "DirectIp", "ProxyIp", "BlockIp", "DomesticDns", "RemoteDns"}

// happRoutingJSON recognizes a Happ routing profile by its shape: an object
// with no "outbounds" and at least one Happ key.
func happRoutingJSON(text string) (happ.Profile, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &m) != nil {
		return happ.Profile{}, false
	}
	if _, xray := m["outbounds"]; xray {
		return happ.Profile{}, false
	}
	for _, k := range happKeys {
		if _, ok := m[k]; ok {
			p, err := happ.DecodeJSON([]byte(text))
			return p, err == nil
		}
	}
	return happ.Profile{}, false
}

func (s *Service) importHappRouting(p happ.Profile, target string) (ImportResult, error) {
	if target == "" {
		return ImportResult{}, fail(CodeRoutingNeedsSubscription, "a Happ routing profile must name the subscription it is for")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	subs, err := s.d.Store.Load()
	if err != nil {
		return ImportResult{}, fail(CodeStore, "cannot read the profile store")
	}
	var cur *profile.Subscription
	for i := range subs {
		if subs[i].ID == target {
			cur = &subs[i]
		}
	}
	if cur == nil {
		return ImportResult{}, fail(CodeNotFound, "no such subscription")
	}
	cur.HappRouting = &p
	// A subscription that already follows its Happ profile follows the new one.
	if cur.Routing != nil && cur.Routing.Kind == profile.SourceHapp {
		r := *cur.Routing
		r.Happ = &p
		cur.Routing = &r
		profs := append([]profile.Profile(nil), cur.Profiles...)
		for i := range profs {
			if profs[i].RoutingSource.Kind == profile.SourceHapp {
				profs[i].RoutingSource.Happ = &p
			}
		}
		cur.Profiles = profs
	}
	if err := s.d.Store.Save(subs); err != nil {
		return ImportResult{}, fail(CodeStore, "cannot save the profile store")
	}
	s.events.publish(Event{Kind: Edited, ID: target})
	return ImportResult{Kind: "happ-routing", Subscription: redacted(*cur)}, nil
}

// importProfiles merges decoded nodes and configs into the manual
// subscription. Profile IDs are content-based, so the same link twice is one
// profile. Nothing is saved unless every new or changed profile passes
// BuildCheck.
func (s *Service) importProfiles(body subbody.Result) (ImportResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	subs, err := s.d.Store.Load()
	if err != nil {
		return ImportResult{}, fail(CodeStore, "cannot read the profile store")
	}
	idx := -1
	for i := range subs {
		if subs[i].ID == ManualID {
			idx = i
		}
	}
	old := profile.Subscription{ID: ManualID, Manual: true}
	if idx >= 0 {
		old = subs[idx]
	}
	// The merged body: stored profiles in place (replaced by a re-imported
	// one with the same ID), then the new ones.
	fresh := map[string]bool{}
	var merged subbody.Result
	for i := range body.Nodes {
		n := body.Nodes[i]
		fresh[link.ID(n)] = true
	}
	for _, c := range body.Configs {
		if id, ok := profile.ConfigID(c); ok {
			fresh[id] = true
		}
	}
	for _, p := range old.Profiles {
		if fresh[p.ID] {
			continue
		}
		if p.Node != nil {
			merged.Nodes = append(merged.Nodes, *p.Node)
		} else if p.Config != nil {
			merged.Configs = append(merged.Configs, p.Config)
		}
	}
	merged.Nodes = append(merged.Nodes, body.Nodes...)
	merged.Configs = append(merged.Configs, body.Configs...)
	next, diff, aerr := profile.Apply(old, subfetch.Result{Body: merged}, s.d.Clock.Now())
	if aerr != nil {
		return ImportResult{}, fail(CodeUnrecognized, "the text holds no usable server")
	}
	next.Manual, next.URL = true, ""
	touched := map[string]bool{}
	for _, id := range append(append([]string(nil), diff.Added...), diff.Changed...) {
		touched[id] = true
	}
	for _, p := range next.Profiles {
		if touched[p.ID] && s.d.BuildCheck(p) != nil {
			return ImportResult{}, fail(CodeInvalidProfile, "a profile in the text is not valid")
		}
	}
	if idx >= 0 {
		subs[idx] = next
	} else {
		subs = append(subs, next)
	}
	if err := s.d.Store.Save(subs); err != nil {
		return ImportResult{}, fail(CodeStore, "cannot save the profile store")
	}
	s.events.publish(Event{Kind: Updated, ID: ManualID, Diff: diff})
	return ImportResult{Kind: "profiles", Subscription: redacted(next), Diff: diff}, nil
}
