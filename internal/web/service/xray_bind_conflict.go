package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	"github.com/GFW-knocker/3x-ui/v3/internal/database/model"
	"github.com/GFW-knocker/3x-ui/v3/internal/util/json_util"
	"github.com/GFW-knocker/3x-ui/v3/internal/xray"
)

// bindConflict names two generated inbounds whose listens cannot coexist.
type bindConflict struct {
	tagA    string
	tagB    string
	listen  string
	listenB string
	port    int
	shared  transportBits
	// refusal is why the kernel will not give one inbound its socket; empty for a pair.
	refusal string
}

func (c bindConflict) String() string {
	if c.refusal != "" {
		return fmt.Sprintf("inbound %q cannot bind %s:%d (%s): %s",
			c.tagA, displayListen(c.listen), c.port, transportTagSuffix(c.shared), c.refusal)
	}
	return fmt.Sprintf("inbounds %q and %q both bind %s:%d (%s)",
		c.tagA, c.tagB, displayListen(c.listen), c.port, transportTagSuffix(c.shared))
}

// unbindableSockets reports sockets newCfg adds that the kernel will not give the core.
// A bind probe skips address coverage already attributed to the running config.
func unbindableSockets(newCfg, runningCfg *xray.Config) []bindConflict {
	if newCfg == nil {
		return nil
	}
	probes := v6OnlyProbes{}
	var conflicts []bindConflict
	for i := range newCfg.InboundConfigs {
		ib := &newCfg.InboundConfigs[i]
		if isNonListeningHandler(ib.Protocol) || isNonListeningStream(string(ib.StreamSettings)) {
			continue
		}
		claims := configPortClaims(ib)
		for _, port := range claims.sortedPorts() {
			conflict := bindConflict{tagA: ib.Tag, listen: configListen(ib.Listen), port: port}
			for _, transport := range []transportBits{transportTCP, transportUDP} {
				if claims[port]&transport == 0 {
					continue
				}
				if refusal := bindRefusal(ib, port, transport, runningCfg, probes); refusal != "" {
					conflict.shared |= transport
					if conflict.refusal == "" {
						conflict.refusal = refusal
					}
				}
			}
			if conflict.refusal != "" {
				conflicts = append(conflicts, conflict)
			}
		}
	}
	slices.SortFunc(conflicts, func(a, b bindConflict) int {
		return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(a.tagA, b.tagA))
	})
	return conflicts
}

// bindRefusal probes a new socket or the extra IPv4 coverage a wildcard gains
// compared with the running config.
func bindRefusal(ib *xray.InboundConfig, port int, transport transportBits, runningCfg *xray.Config, probes v6OnlyProbes) string {
	bind := configBind(ib)
	served, coversIPv4Wildcard := false, false
	if runningCfg != nil {
		for i := range runningCfg.InboundConfigs {
			running := &runningCfg.InboundConfigs[i]
			if isNonListeningHandler(running.Protocol) || isNonListeningStream(string(running.StreamSettings)) ||
				configPortClaims(running)[port]&transport == 0 {
				continue
			}
			runningBind := probes.reprobedBind(running, transport)
			families, wildcard, _ := bindFamilies(runningBind)
			served = served || listenOverlaps(bind, runningBind)
			coversIPv4Wildcard = coversIPv4Wildcard || wildcard && families&familyIPv4 != 0
		}
	}
	wantsV6Only := bind.v6only && isAnyListen(bind.listen)
	if !served {
		var err error
		if wantsV6Only {
			err = probes.probe(ib, port, transport)
		} else {
			host := bind.listen
			if host == "" {
				host = "0.0.0.0"
			}
			err = probeBind("", host, port, transport)
		}
		if refusal := bindErrorRefusal(err, xray.InboundUsesTproxy(ib)); refusal != "" || !wantsV6Only {
			return refusal
		}
	}
	if wantsV6Only {
		err := probes.effective(ib, transport)
		if err == nil {
			return ""
		}
		if buildErr, ok := errors.AsType[sockoptBuildError](err); ok {
			return buildErr.Error()
		}
	}
	// Reuse-port can let a probe coexist with departing concrete listeners, but
	// the kernel's decision can depend on the other sockets still present.
	if coversIPv4Wildcard || !isAnyListen(bind.listen) {
		return ""
	}
	refusal := bindErrorRefusal(probeBind("4", "0.0.0.0", port, transport), false)
	if refusal != "" && wantsV6Only {
		return errV6OnlyNotEffective.Error() + ": " + refusal
	}
	return refusal
}

// probeBind binds a socket the way the core will and lets it go again.
func probeBind(family, host string, port int, transport transportBits) error {
	listen := net.ListenConfig{Control: coreListenControl}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	if transport == transportUDP {
		conn, err := listen.ListenPacket(context.Background(), "udp"+family, address)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	listener, err := listen.Listen(context.Background(), "tcp"+family, address)
	if err != nil {
		return err
	}
	return listener.Close()
}

// bindErrorRefusal names the failures the core, as the panel's child, is sure to share;
// any other is the core's to report.
func bindErrorRefusal(err error, transparent bool) string {
	switch {
	case errors.Is(err, bindAddrInUse):
		return "another process holds it"
	// IP_TRANSPARENT lets a tproxy inbound bind an address the host does not hold.
	case errors.Is(err, bindAddrNotAvail) && !transparent:
		return "this host has no such address"
	case errors.Is(err, bindDenied):
		return "the panel may not bind it"
	}
	return ""
}

// bindConflicts reports inbounds of newCfg whose sockets collide. A collision the
// running config already serves is excused: it is demonstration, not a guess.
func bindConflicts(newCfg, runningCfg *xray.Config) []bindConflict {
	conflicts := rawBindConflicts(newCfg)
	if len(conflicts) == 0 {
		return nil
	}
	excused := runningBindPairs(runningCfg)
	if len(excused) == 0 {
		return conflicts
	}
	kept := make([]bindConflict, 0, len(conflicts))
	for _, c := range conflicts {
		if _, ok := excused[bindPairKey(c)]; !ok {
			kept = append(kept, c)
		}
	}
	return kept
}

func configBind(ib *xray.InboundConfig) bindAddr {
	return bindAddr{listen: configListen(ib.Listen), v6only: streamV6Only(string(ib.StreamSettings))}
}

// boundInbound is a listening inbound with the transports it binds on one port.
type boundInbound struct {
	ib   *xray.InboundConfig
	bits transportBits
}

// listeningInboundsByPort groups listening inbounds by port; shared by bind checks.
func listeningInboundsByPort(cfg *xray.Config) map[int][]boundInbound {
	if cfg == nil {
		return nil
	}
	byPort := make(map[int][]boundInbound, len(cfg.InboundConfigs))
	for i := range cfg.InboundConfigs {
		ib := &cfg.InboundConfigs[i]
		if isNonListeningHandler(ib.Protocol) || isNonListeningStream(string(ib.StreamSettings)) {
			continue
		}
		for port, bits := range configPortClaims(ib) {
			if port > 0 {
				byPort[port] = append(byPort[port], boundInbound{ib: ib, bits: bits})
			}
		}
	}
	return byPort
}

// rawBindConflicts groups inbounds by port first: only a port two inbounds share
// is worth parsing transports for, which keeps the probe free on clean configs.
func rawBindConflicts(cfg *xray.Config) []bindConflict {
	byPort := listeningInboundsByPort(cfg)
	var conflicts []bindConflict
	for port, group := range byPort {
		if len(group) < 2 {
			continue
		}
		for i := range group {
			left := group[i].ib
			for j := i + 1; j < len(group); j++ {
				right := group[j].ib
				listenLeft, listenRight := configListen(left.Listen), configListen(right.Listen)
				bindLeft := bindAddr{listen: listenLeft, v6only: streamV6Only(string(left.StreamSettings))}
				bindRight := bindAddr{listen: listenRight, v6only: streamV6Only(string(right.StreamSettings))}
				if !listenOverlaps(bindLeft, bindRight) {
					continue
				}
				// One port carrying tcp on one inbound and udp on another is a
				// supported deployment (vless/tcp + hysteria2/udp), never a clash.
				shared := group[i].bits & group[j].bits
				if shared == 0 {
					continue
				}
				conflicts = append(conflicts, bindConflict{
					tagA:    left.Tag,
					tagB:    right.Tag,
					listen:  listenLeft,
					listenB: listenRight,
					port:    port,
					shared:  shared,
				})
			}
		}
	}
	// Port grouping iterates a map: order the report so the first conflict the
	// caller shows is the same on every restart.
	slices.SortFunc(conflicts, func(a, b bindConflict) int {
		return cmp.Or(cmp.Compare(a.port, b.port), cmp.Compare(a.tagA, b.tagA), cmp.Compare(a.tagB, b.tagB))
	})
	return conflicts
}

// runningBindPairs is what the core is demonstrably binding right now, keyed the
// way a new config's conflicts are, so only the identical one is excused.
func runningBindPairs(cfg *xray.Config) map[string]struct{} {
	conflicts := rawBindConflicts(cfg)
	if len(conflicts) == 0 {
		return nil
	}
	pairs := make(map[string]struct{}, len(conflicts))
	for _, c := range conflicts {
		pairs[bindPairKey(c)] = struct{}{}
	}
	return pairs
}

// bindPairKey is the socket set an excuse was granted for: the two listens, the
// port and the shared transports, never the tags, which the generator reorders.
func bindPairKey(c bindConflict) string {
	left, right := c.listen, c.listenB
	if left > right {
		left, right = right, left
	}
	return fmt.Sprintf("%d\x00%s\x00%s\x00%d", c.port, left, right, c.shared)
}

func displayListen(listen string) string {
	if isAnyListen(listen) {
		return "*"
	}
	return listen
}

// configListen decodes a generated inbound's listen field: absent or empty means
// every address, which is what the core does with an empty listen too.
func configListen(raw json_util.RawMessage) string {
	var listen string
	if len(raw) == 0 || json.Unmarshal(raw, &listen) != nil {
		return ""
	}
	return listen
}

// configPortClaims reads a generated inbound's ports and transports through the same
// rule the save-time guards use, so the two cannot drift apart.
func configPortClaims(ib *xray.InboundConfig) portClaims {
	// "socks" is the panel's own bridge shape (injectAmneziawgnetSocks and
	// friends): its udp flag lives in settings like a mixed inbound's.
	protocol := model.Protocol(ib.Protocol)
	if ib.Protocol == "socks" {
		protocol = model.Mixed
	}
	return inboundPortClaims(protocol, ib.Port, string(ib.StreamSettings), string(ib.Settings))
}
