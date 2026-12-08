package protect

import (
	"testing"

	"github.com/ArtikGenius/zatvor/internal/protect/rules"
)

const outs = `"outbounds":[{"tag":"proxy","protocol":"vless"},{"tag":"direct","protocol":"freedom"},{"tag":"block","protocol":"blackhole"}]`

func cfgJSON(routing, dns string) []byte {
	s := `{"inbounds":[{"tag":"mixed","port":20800}],` + outs + `,"routing":` + routing
	if dns != "" {
		s += `,"dns":` + dns
	}
	return []byte(s + "}")
}

func TestAnalyzeDNS(t *testing.T) {
	cases := []struct {
		name   string
		cfg    []byte
		domain string
		want   rules.Verdict
	}{
		{"all-proxy preset", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"network":"tcp,udp","outboundTag":"proxy"}]}`, ""), "claude.ai", rules.OK},
		{"selected-only, listed", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["domain:claude.ai","domain:anthropic.com"],"outboundTag":"proxy"},{"network":"tcp,udp","outboundTag":"direct"}]}`, ""), "api.anthropic.com", rules.OK},
		{"selected-only, not listed", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["domain:claude.ai"],"outboundTag":"proxy"},{"network":"tcp,udp","outboundTag":"direct"}]}`, ""), "chatgpt.com", rules.Bad},
		{"all-except-ru: geosite undecidable", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"domain":["geosite:category-ru","domain:ru"],"outboundTag":"direct"},{"ip":["geoip:ru","geoip:private"],"outboundTag":"direct"},{"network":"tcp,udp","outboundTag":"proxy"}]}`, ""), "claude.ai", rules.Unknown},
		{"ip rules only, system resolver", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"ip":["10.0.0.0/8"],"outboundTag":"direct"}]}`, ""), "claude.ai", rules.Bad},
		{"ip rules only, dns via proxy", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"ip":["10.0.0.0/8"],"outboundTag":"direct"}]}`, `{"servers":["1.1.1.1"]}`), "claude.ai", rules.OK},
		{"dns server routed direct", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[{"ip":["1.1.1.1"],"outboundTag":"direct"}]}`, `{"servers":["1.1.1.1"]}`), "claude.ai", rules.Bad},
		{"+local server", cfgJSON(`{"domainStrategy":"IPIfNonMatch","rules":[]}`, `{"servers":["https+local://1.1.1.1/dns-query"]}`), "claude.ai", rules.Bad},
		{"domain server for the service", cfgJSON(`{"domainStrategy":"IPOnDemand","rules":[{"ip":["8.8.8.8"],"outboundTag":"direct"},{"network":"tcp","outboundTag":"proxy"}]}`, `{"servers":[{"address":"localhost","domains":["domain:claude.ai"]},"1.1.1.1"]}`), "claude.ai", rules.Bad},
		{"AsIs default proxy", cfgJSON(`{"rules":[]}`, ""), "claude.ai", rules.OK},
		{"AsIs routed direct by name", cfgJSON(`{"rules":[{"domain":["full:claude.ai"],"outboundTag":"direct"}]}`, ""), "claude.ai", rules.Bad},
		{"user field undecidable", cfgJSON(`{"rules":[{"user":["a"],"outboundTag":"direct"}]}`, ""), "claude.ai", rules.Unknown},
		{"inbound rule for another inbound", cfgJSON(`{"rules":[{"inboundTag":["probe"],"outboundTag":"direct"}]}`, ""), "claude.ai", rules.OK},
	}
	for _, c := range cases {
		got, per := AnalyzeDNS(c.cfg, "mixed", []string{c.domain})
		if got != c.want || per[c.domain] != c.want {
			t.Errorf("%s: got %s (%v), want %s", c.name, got, per, c.want)
		}
	}
	if v, _ := AnalyzeDNS([]byte("not json"), "mixed", []string{"a.b"}); v != rules.Unknown {
		t.Errorf("garbage config: %s, want unknown", v)
	}
	a, _ := parseConfig(cfgJSON(`{"rules":[]}`, ""))
	if a.inboundTag(20800) != "mixed" {
		t.Error("inbound tag by port")
	}
}
