package network

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Job types of the network module.
const (
	JobCountries = "network.countries.refresh"
	JobAddresses = "network.addresses.check"
	JobMail      = "network.mail.check"
)

func jobOptions(title string) jobs.Options {
	return jobs.Options{Title: title, Actor: systemActor, Scope: store.ServerScope()}
}

// handleJobs puts the module's job types on the panel's queue, once.
func (m *Module) handleJobs(svc *modules.Services) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.handled || svc.Jobs == nil {
		return nil
	}
	for _, t := range []jobs.Type{
		{Name: JobCountries, Timeout: 30 * time.Minute, Retries: 2, Backoff: 10 * time.Minute, Resume: true, Run: m.runCountries},
		{Name: JobAddresses, Timeout: 30 * time.Minute, Resume: true, Run: m.runAddressChecks},
		{Name: JobMail, Timeout: 5 * time.Minute, Resume: true, Run: m.runMailCheck},
	} {
		if err := svc.Jobs.Handle(t); err != nil {
			return err
		}
	}
	m.handled = true
	return nil
}

// runCountries downloads the countries' address lists and blocks the
// blocked countries' networks from them.
func (m *Module) runCountries(ctx context.Context, job *jobs.Job, _ json.RawMessage, r jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	r.Progress(0, 3, "Downloading the registries' lists")
	refreshed, err := RefreshCountryData.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, ErrCountryData.Wrap(err, "reason", err.Error())
	}
	for name, why := range refreshed.Failed {
		r.Log(slog.LevelWarn, "a registry's list couldn't be downloaded; what was kept of it before stays", "registry", name, "reason", why)
	}
	fw, err := singleton(ctx, svc.Store, Firewall)
	if err != nil || fw == nil {
		return refreshed, err
	}
	r.Progress(1, 3, "Blocking the blocked countries")
	synced, err := SyncCountrySets.Call(ctx, svc.Agent, SyncCountrySetsInput{Countries: fw.Spec.Countries}, agent.CallOptions{Owner: fw.ID})
	if err != nil {
		return nil, err
	}
	r.Progress(2, 3, "Keeping the firewall across reboots")
	if _, err := agent.PersistFirewall.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{Owner: fw.ID}); err != nil {
		return nil, err
	}
	at := refreshed.UpdatedAt
	err = m.keepStatus(ctx, fw.ID, "countries", func(raw json.RawMessage) (any, error) {
		var st FirewallStatus
		_ = json.Unmarshal(raw, &st)
		if st.Countries == nil {
			st.Countries = &CountryData{}
		}
		st.Countries.UpdatedAt, st.Countries.Registries, st.Countries.Sizes = &at, refreshed.Registries, refreshed.Sizes
		st.Countries.Blocked, st.Countries.Missing, st.Countries.Error = synced.Blocked, synced.Missing, ""
		return st, nil
	})
	if err != nil {
		return nil, err
	}
	m.publish(ctx, events.Event{
		Type: EventCountriesRefreshed, Severity: events.SeverityInfo, Subject: fw.ID, Kind: Firewall.Name(),
		Message: fmt.Sprintf("The countries' address lists were downloaded from %d registries.", len(refreshed.Registries)),
		Data:    eventData(CountriesData{Registries: refreshed.Registries, Blocked: synced.Blocked}),
	})
	r.Progress(3, 3, "Done")
	return synced, nil
}

// AddressCheck is what checking an address found.
type AddressCheck struct {
	Address string `json:"address" doc:"The address checked: the public one the world reaches, when NAT maps it" example:"203.0.113.10"`
	// ReverseNames are what its PTR records give.
	ReverseNames []string `json:"reverseNames,omitempty" doc:"The names its reverse DNS gives"`
	// ReverseMatches says whether the name it should have is among them.
	ReverseMatches *bool             `json:"reverseMatches,omitempty" doc:"Whether its reverse DNS gives the name it should, when it should give one"`
	Blocklists     []BlocklistResult `json:"blocklists,omitempty" doc:"What each DNS blocklist said"`
	Listed         bool              `json:"listed" doc:"Whether any blocklist lists it"`
	// Skipped says why it wasn't checked, such as a private address with
	// no public one, which the world never sees.
	Skipped string    `json:"skipped,omitempty" doc:"Why the address wasn't checked"`
	At      time.Time `json:"at" doc:"When it was checked"`
}

// checkAddress looks up an address's reverse DNS and asks the blocklists
// about it, through the server's own resolver, and records what it found.
func (m *Module) checkAddress(ctx context.Context, svc *modules.Services, obj *store.Object[AddressSpec, AddressStatus], zones []string) (AddressCheck, error) {
	res := AddressCheck{At: time.Now().UTC()}
	addr := networkAddress(obj).Reached()
	res.Address = addr.String()
	switch {
	case !addr.IsValid():
		res.Skipped = "the address isn't valid"
	case !publicAddress(addr):
		res.Skipped = "the address is private and has no public address, so the world never sees it"
	}
	if res.Skipped == "" {
		names, err := agent.LookupAddress.Call(ctx, svc.Agent, agent.LookupAddressInput{Address: addr}, agent.CallOptions{Owner: obj.ID})
		if err != nil {
			return res, err
		}
		res.ReverseNames = names.Names
		if want := strings.TrimSuffix(obj.Spec.ReverseName, "."); want != "" {
			ok := containsFold(names.Names, want)
			res.ReverseMatches = &ok
		}
		for _, zone := range zones {
			b := BlocklistResult{Zone: zone}
			found, err := agent.LookupName.Call(ctx, svc.Agent, agent.LookupNameInput{Name: blocklistName(addr, zone)}, agent.CallOptions{Owner: obj.ID})
			switch {
			case err != nil:
				b.Error = err.Error()
			case found.Found:
				for _, a := range found.Addresses {
					b.Codes = append(b.Codes, a.String())
				}
				if refused(found.Addresses) {
					b.Error = "the blocklist refused to answer; it may not answer the server's resolver"
				} else {
					b.Listed = true
				}
			}
			res.Listed = res.Listed || b.Listed
			res.Blocklists = append(res.Blocklists, b)
		}
	}
	wasListed := obj.Status.Listed
	err := m.keepStatus(ctx, obj.ID, "checks", func(raw json.RawMessage) (any, error) {
		var st AddressStatus
		_ = json.Unmarshal(raw, &st)
		st.ReverseNames, st.Blocklists, st.Listed, st.CheckedAt = res.ReverseNames, res.Blocklists, res.Listed, &res.At
		return st, nil
	})
	if err != nil {
		return res, err
	}
	switch {
	case res.Listed && !wasListed:
		var zones []string
		for _, b := range res.Blocklists {
			if b.Listed {
				zones = append(zones, b.Zone)
			}
		}
		m.publish(ctx, events.Event{
			Type: EventAddressListed, Severity: events.SeverityWarning, Subject: obj.ID, Kind: Address.Name(),
			Message: fmt.Sprintf("%s is on the blocklists %s.", res.Address, strings.Join(zones, ", ")),
			Data:    eventData(ListedData{Address: res.Address, Blocklists: zones}),
		})
	case !res.Listed && wasListed:
		m.publish(ctx, events.Event{
			Type: EventAddressDelisted, Severity: events.SeverityInfo, Subject: obj.ID, Kind: Address.Name(),
			Message: res.Address + " is on no blocklist any more.", Data: eventData(ListedData{Address: res.Address}),
		})
	}
	return res, nil
}

// blocklistName is the name a DNS blocklist answers for an address: the
// address reversed, by byte for IPv4 and by nibble for IPv6, in its zone.
func blocklistName(addr netip.Addr, zone string) string {
	addr = addr.Unmap()
	var parts []string
	if addr.Is4() {
		b := addr.As4()
		for i := 3; i >= 0; i-- {
			parts = append(parts, fmt.Sprint(b[i]))
		}
	} else {
		b := addr.As16()
		const hex = "0123456789abcdef"
		for i := 15; i >= 0; i-- {
			parts = append(parts, string(hex[b[i]&0xf]), string(hex[b[i]>>4]))
		}
	}
	return strings.Join(parts, ".") + "." + zone
}

// refused reports whether a blocklist's answer says it refused the query,
// as Spamhaus answers 127.255.255.252 to 127.255.255.255 to resolvers it
// doesn't serve, rather than that it lists the address.
func refused(answers []netip.Addr) bool {
	for _, a := range answers {
		b := a.Unmap().As4()
		if !a.Unmap().Is4() || b[0] != 127 || (b[1] == 255 && b[2] == 255) {
			return true
		}
	}
	return false
}

// blocklistZones are the blocklists the settings name.
func blocklistZones(ctx context.Context, rd store.Reader) []string {
	s, err := singleton(ctx, rd, Settings)
	if err != nil || s == nil {
		return defaultBlocklists
	}
	return s.Spec.Blocklists
}

// runAddressChecks checks every address the world sees.
func (m *Module) runAddressChecks(ctx context.Context, job *jobs.Job, _ json.RawMessage, r jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	addresses, err := listAll(ctx, svc.Store, Address)
	if err != nil {
		return nil, err
	}
	zones := blocklistZones(ctx, svc.Store)
	listed := 0
	for i, a := range addresses {
		r.Progress(int64(i), int64(len(addresses)), "Checking "+a.Spec.Address)
		res, err := m.checkAddress(ctx, svc, a, zones)
		if err != nil {
			r.Log(slog.LevelWarn, "an address couldn't be checked", "address", a.Spec.Address, "error", err)
			continue
		}
		if res.Listed {
			listed++
		}
	}
	r.Progress(int64(len(addresses)), int64(len(addresses)), "Done")
	return map[string]int{"checked": len(addresses), "listed": listed}, nil
}

// mailSource is the address the server's own mail leaves from: its mail
// address that belongs to no account, when it has one.
func mailSource(ctx context.Context, rd store.Reader) netip.Addr {
	addresses, err := listAll(ctx, rd, Address)
	if err != nil {
		return netip.Addr{}
	}
	for _, a := range addresses {
		if a.Spec.Role == capabilities.AddressMail && a.Spec.Owner == "" {
			if ip, err := netip.ParseAddr(a.Spec.Address); err == nil && ip.Unmap().Is4() {
				return ip.Unmap()
			}
		}
	}
	return netip.Addr{}
}

// checkMail tries to reach a mail server's port 25 from the server, which
// many providers block until asked, and records how it went.
func (m *Module) checkMail(ctx context.Context, svc *modules.Services) (MailCheck, error) {
	settings, err := singleton(ctx, svc.Store, Settings)
	if err != nil {
		return MailCheck{}, err
	}
	target := defaultMailProbe
	if settings != nil && settings.Spec.MailProbe != "" {
		target = settings.Spec.MailProbe
	}
	source := mailSource(ctx, svc.Store)
	res, err := agent.DialMail.Call(ctx, svc.Agent, agent.DialMailInput{Address: target, Source: source}, agent.CallOptions{})
	if err != nil {
		return MailCheck{}, err
	}
	check := MailCheck{Target: target, At: time.Now().UTC(), Open: res.Connected && strings.HasPrefix(res.Greeting, "220")}
	if source.IsValid() {
		check.Source = source.String()
	}
	check.Result = res.Greeting
	if !res.Connected {
		check.Result = res.Error
	}
	was := settings != nil && settings.Status.Mail != nil && settings.Status.Mail.Open
	if !check.Open {
		check.Since = check.At
		if settings != nil && settings.Status.Mail != nil && !settings.Status.Mail.Since.IsZero() {
			check.Since = settings.Status.Mail.Since
		}
	}
	if settings != nil {
		if err := m.setSettingsStatus(ctx, "mail", func(st *SettingsStatus) { st.Mail = &check }); err != nil {
			return check, err
		}
	}
	if !check.Open && (settings == nil || settings.Status.Mail == nil || was) {
		m.publish(ctx, events.Event{
			Type: EventMailBlocked, Severity: events.SeverityWarning, Kind: Settings.Name(),
			Message: "Mail can't leave the server: " + target + " didn't answer on port 25. Many providers block it until asked.",
			Data:    eventData(check),
		})
	}
	return check, nil
}

func (m *Module) runMailCheck(ctx context.Context, job *jobs.Job, _ json.RawMessage, r jobs.Reporter) (any, error) {
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	r.Progress(0, 1, "Connecting to a mail server")
	res, err := m.checkMail(ctx, svc)
	if err != nil {
		return nil, err
	}
	r.Progress(1, 1, "Done")
	return res, nil
}
