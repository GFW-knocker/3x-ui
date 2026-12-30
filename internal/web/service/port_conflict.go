package service

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/GFW-knocker/3x-ui/v3/internal/amneziawg"
	"github.com/GFW-knocker/3x-ui/v3/internal/amneziawgnet"
	"github.com/GFW-knocker/3x-ui/v3/internal/database"
	"github.com/GFW-knocker/3x-ui/v3/internal/database/model"
	"github.com/GFW-knocker/3x-ui/v3/internal/tuic"
	"github.com/GFW-knocker/3x-ui/v3/internal/util/common"

	"github.com/GFW-knocker/Xray-core/infra/conf"
	"gorm.io/gorm"
)

type transportBits uint8

const (
	transportTCP transportBits = 1 << iota
	transportUDP
)

func inboundTransports(protocol model.Protocol, streamSettings, settings string) transportBits {
	// peek at streamSettings.network to spot udp-based transports.
	// parse errors are non-fatal: missing or weird streamSettings just
	// keeps the default tcp bit below.
	network := ""
	if streamSettings != "" {
		var ss map[string]any
		if json.Unmarshal([]byte(streamSettings), &ss) == nil {
			if n, _ := ss["network"].(string); n != "" {
				network = n
			}
		}
	}

	// protocols that ignore streamSettings entirely, except hysteria's "hytcp",
	// which carries its datagrams over TCP lanes on the inbound port.
	switch protocol {
	case model.Hysteria:
		if network == "hytcp" {
			return transportTCP
		}
		return transportUDP
	case model.WireGuard, model.AmneziaWG, model.TUIC:
		return transportUDP
	case model.MTProto:
		return transportTCP
	}

	var bits transportBits
	switch network {
	case "kcp", "quic":
		bits |= transportUDP
	default:
		bits |= transportTCP
	}

	// a few protocols carry their L4 choice in settings instead of (or in
	// addition to) streamSettings: SS / Tunnel via a CSV field that wins
	// outright, Mixed via an additive udp boolean.
	switch protocol {
	case model.Shadowsocks, model.Tunnel:
		key := "network"
		if protocol == model.Tunnel {
			key = "allowedNetwork"
		}
		if n, ok := settingsField(settings, key).(string); ok && n != "" {
			bits = 0
			for part := range strings.SplitSeq(n, ",") {
				switch strings.TrimSpace(part) {
				case "tcp":
					bits |= transportTCP
				case "udp":
					bits |= transportUDP
				}
			}
		}
	case model.Mixed:
		// socks/http "mixed" inbound: settings.udp=true means it
		// also relays udp on the same port (socks5 udp associate).
		if udpOn, _ := settingsField(settings, "udp").(bool); udpOn {
			bits |= transportUDP
		}
	}

	// safety net: never return zero, even if every parse failed.
	if bits == 0 {
		bits = transportTCP
	}
	return bits
}

// portClaims maps each port an inbound's listeners hold to the transports held there.
type portClaims map[int]transportBits

// inboundPortClaims lists what the core binds for an inbound: quictcp/hytcp lane "ports"
// replace the inbound port, so the core listens on TCP on each of them and nowhere else.
func inboundPortClaims(protocol model.Protocol, port int, streamSettings, settings string) portClaims {
	if lanes, err := tcpLanePorts(streamSettings); err == nil && len(lanes) > 0 {
		claims := make(portClaims, len(lanes))
		for _, lane := range lanes {
			claims[lane] = transportTCP
		}
		return claims
	}
	return portClaims{port: inboundTransports(protocol, streamSettings, settings)}
}

func rowPortClaims(ib *model.Inbound) portClaims {
	return inboundPortClaims(ib.Protocol, ib.Port, ib.StreamSettings, ib.Settings)
}

// sortedPorts keeps the reported conflict the same on every save.
func (c portClaims) sortedPorts() []int {
	ports := make([]int, 0, len(c))
	for port := range c {
		ports = append(ports, port)
	}
	slices.Sort(ports)
	return ports
}

// tcpLaneMaxPorts mirrors the core's tcplane cap: one listener per lane port.
const tcpLaneMaxPorts = 1024

// tcpLanePorts expands a quictcp/hytcp stream's lane "ports" with the core's own parser,
// duplicates kept as the core counts them; nil when the stream sets none.
func tcpLanePorts(streamSettings string) ([]int, error) {
	if !strings.Contains(streamSettings, `"ports"`) {
		return nil, nil
	}
	var stream map[string]json.RawMessage
	if json.Unmarshal([]byte(streamSettings), &stream) != nil {
		return nil, nil
	}
	var network string
	_ = json.Unmarshal(stream["network"], &network)
	network = strings.ToLower(network)
	if network != "quictcp" && network != "hytcp" {
		return nil, nil
	}
	var lane struct {
		Ports json.RawMessage `json:"ports"`
	}
	if raw := stream[network+"Settings"]; len(raw) == 0 || json.Unmarshal(raw, &lane) != nil {
		return nil, nil
	}
	if len(lane.Ports) == 0 || string(lane.Ports) == "null" {
		return nil, nil
	}
	var list conf.PortList
	if err := json.Unmarshal(lane.Ports, &list); err != nil {
		return nil, err
	}
	built := list.Build().Ports()
	ports := make([]int, 0, len(built))
	for _, port := range built {
		ports = append(ports, int(port))
	}
	return ports, nil
}

// validateTcpLanePorts refuses lane ports the core would reject, which fails the whole config.
func validateTcpLanePorts(streamSettings string) error {
	ports, err := tcpLanePorts(streamSettings)
	if err != nil {
		return common.NewError("Invalid lane ports: ", err)
	}
	if len(ports) > tcpLaneMaxPorts {
		return common.NewErrorf("Lane ports list %d ports; Xray listens on at most %d. Use a shorter range.",
			len(ports), tcpLaneMaxPorts)
	}
	return nil
}

// inboundsHoldingPort narrows q to the rows whose listeners hold port, lane ports included.
func inboundsHoldingPort(q *gorm.DB, port int) ([]*model.Inbound, error) {
	var rows []*model.Inbound
	if err := q.Where("(port = ? OR stream_settings LIKE ?)", port, `%"ports"%`).Find(&rows).Error; err != nil {
		return nil, err
	}
	holders := rows[:0]
	for _, row := range rows {
		if rowPortClaims(row)[port] != 0 {
			holders = append(holders, row)
		}
	}
	return holders, nil
}

// bindAddr is a listen address plus sockopt.v6only. xray listens on "tcp"/"udp",
// so Go opens every wildcard, 0.0.0.0 included, dual-stack unless v6only is set.
type bindAddr struct {
	listen string
	v6only bool
}

var loopbackBind = bindAddr{listen: "127.0.0.1"}

func inboundBindAddr(ib *model.Inbound) bindAddr {
	return bindAddr{listen: ib.Listen, v6only: streamV6Only(ib.StreamSettings)}
}

// streamV6Only folds case as the core's JSON decoding does: the inbound form saves
// the key as "V6Only".
func streamV6Only(streamSettings string) bool {
	if !containsFoldASCII(streamSettings, "v6only") {
		return false
	}
	var stream struct {
		Sockopt struct {
			V6Only bool `json:"v6only"`
		} `json:"sockopt"`
	}
	_ = json.Unmarshal([]byte(streamSettings), &stream)
	return stream.Sockopt.V6Only
}

// sharedTransports are the transports on which two inbounds would bind the same socket.
func sharedTransports(a, b *model.Inbound) transportBits {
	if !listenOverlaps(inboundBindAddr(a), inboundBindAddr(b)) {
		return 0
	}
	var shared transportBits
	claimsB := rowPortClaims(b)
	for port, bits := range rowPortClaims(a) {
		shared |= bits & claimsB[port]
	}
	return shared
}

func listenOverlaps(a, b bindAddr) bool {
	if a.listen == b.listen {
		return true
	}
	familiesA, wildcardA, okA := bindFamilies(a)
	familiesB, wildcardB, okB := bindFamilies(b)
	if !okA || !okB {
		return wildcardA || wildcardB
	}
	return (wildcardA || wildcardB) && familiesA&familiesB != 0
}

type addrFamily uint8

const (
	familyIPv4 addrFamily = 1 << iota
	familyIPv6
)

// bindFamilies reports the address families a listen claims; ok is false for a
// listen that is not an IP, such as a unix socket path.
func bindFamilies(a bindAddr) (families addrFamily, wildcard, ok bool) {
	if isAnyListen(a.listen) {
		if a.v6only {
			return familyIPv6, true, true
		}
		return familyIPv4 | familyIPv6, true, true
	}
	ip := net.ParseIP(a.listen)
	if ip == nil {
		return 0, false, false
	}
	if ip.To4() != nil {
		return familyIPv4, false, true
	}
	return familyIPv6, false, true
}

func isAnyListen(s string) bool {
	return s == "" || s == "0.0.0.0" || s == "::" || s == "::0"
}

type portConflictDetail struct {
	InboundID int
	Remark    string
	Tag       string
	Listen    string
	Port      int
	// Relay marks Port as an automatic loopback relay port, not a configured one.
	Relay bool
	// ForwardedBy is the peer whose port forward holds Port, when that is the
	// reason for the conflict.
	ForwardedBy string
	// PanelListener names the panel's own socket holding Port, when no inbound does.
	PanelListener string
	Transports    transportBits
}

// inboundLabel is how a conflict message names an inbound: remark, else tag, with its id.
func inboundLabel(remark, tag string, id int) string {
	name := remark
	if name == "" {
		name = tag
	}
	switch {
	case name == "":
		return fmt.Sprintf("#%d", id)
	case id > 0:
		return fmt.Sprintf("'%s' (#%d)", name, id)
	}
	// reserved/system inbounds (e.g. the Xray API) have no DB id.
	return fmt.Sprintf("'%s'", name)
}

func listenLabel(listen string) string {
	if isAnyListen(listen) {
		return "*"
	}
	return listen
}

// String renders the detail as a single-line, user-facing summary.
func (d *portConflictDetail) String() string {
	name := inboundLabel(d.Remark, d.Tag, d.InboundID)
	listen := listenLabel(d.Listen)
	port := fmt.Sprintf("port %d", d.Port)
	if d.Relay {
		port = fmt.Sprintf("relay port %d", d.Port)
	}
	if d.PanelListener != "" {
		return fmt.Sprintf("%s (%s) already used by this panel's own %s on %s",
			port, transportTagSuffix(d.Transports), d.PanelListener, listen)
	}
	if d.ForwardedBy != "" {
		return fmt.Sprintf("%s (%s) already forwarded on inbound %s on %s by its client %s",
			port, transportTagSuffix(d.Transports), name, listen, d.ForwardedBy)
	}
	return fmt.Sprintf("%s (%s) already used by inbound %s on %s",
		port, transportTagSuffix(d.Transports), name, listen)
}

// defaultXrayAPIPort is the loopback port of the internal Xray API inbound
// (tag "api") seeded into the config template. Used as a fallback when the
// template can't be parsed.
const defaultXrayAPIPort = 62789

// reservedAPIPort returns the port of the internal Xray API inbound declared
// in the config template, falling back to defaultXrayAPIPort.
func reservedAPIPort() int {
	tmpl, _ := (&SettingService{}).GetXrayConfigTemplate()
	return templateAPIPort(tmpl)
}

func templateAPIPort(tmpl string) int {
	var parsed struct {
		Inbounds []struct {
			Port int    `json:"port"`
			Tag  string `json:"tag"`
		} `json:"inbounds"`
	}
	if json.Unmarshal([]byte(tmpl), &parsed) != nil {
		return defaultXrayAPIPort
	}
	for _, in := range parsed.Inbounds {
		if in.Tag == "api" && in.Port > 0 {
			return in.Port
		}
	}
	return defaultXrayAPIPort
}

// checkPortConflict reads outside any transaction; callers that must not race a
// concurrent create use checkPortConflictTx inside their own transaction.
func (s *InboundService) checkPortConflict(inbound *model.Inbound, ignoreId int) (*portConflictDetail, error) {
	return checkPortConflictTx(database.GetDB(), inbound, ignoreId)
}

func checkPortConflictTx(db *gorm.DB, inbound *model.Inbound, ignoreId int) (*portConflictDetail, error) {
	newClaims := rowPortClaims(inbound)

	// The internal Xray API inbound (tag "api", loopback TCP) isn't a DB row,
	// so a local user inbound reusing its port would leave Xray binding the
	// port twice (#5304). Nodes run their own Xray, so this only applies to
	// the local panel.
	if apiPort := reservedAPIPort(); inbound.NodeID == nil && newClaims[apiPort]&transportTCP != 0 &&
		listenOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		return &portConflictDetail{
			Tag:        "api",
			Listen:     "127.0.0.1",
			Port:       apiPort,
			Transports: transportTCP,
		}, nil
	}

	// Egress SOCKS server holds loopback EgressPort when AWG outbounds are
	// active; conflict check prevents inbounds from colliding with it.
	if egressPort := amneziawgnet.EgressPort(); inbound.NodeID == nil && newClaims[egressPort]&transportTCP != 0 &&
		listenOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		return &portConflictDetail{
			Tag:        "amneziawg-egress",
			Listen:     "127.0.0.1",
			Port:       egressPort,
			Transports: transportTCP,
		}, nil
	}

	// The panel binds its web and subscription sockets before Xray starts, so an
	// inbound on either leaves Xray unable to listen at all.
	listeners, err := livePanelListeners()
	if err != nil {
		return nil, err
	}
	if held := panelListenerClaiming(listeners, inbound); held != nil {
		return held.conflict(), nil
	}

	// Local embedded inbounds reserve an automatically assigned Xray SOCKS relay port.
	if inbound.NodeID == nil && listenOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		conflict, err := checkAmneziawgnetSocksConflict(db, newClaims, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
		conflict, err = checkTuicRelayConflict(db, newClaims, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
	}

	// The reverse direction, only meaningful once the id is known -- AddInbound
	// runs it after Save. Only a local row owns a relay slot (#6537 review).
	if inbound.NodeID == nil && inbound.Protocol == model.AmneziaWG && ignoreId > 0 {
		if self := amneziawgnetSocksSelfConflict(inbound, ignoreId); self != "" {
			return nil, common.NewError(self)
		}
		conflict, err := checkAmneziawgnetSocksRelayCollision(db, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
		conflict, err = checkAmneziawgnetSocksReverseConflict(db, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
	}

	// A forwarded port is not a column and not a relay slot, so the query below
	// cannot see it either: the port is bound by the peer's forward listener.
	forwardedBy, err := amneziawgForwardedPortOwner(db, inbound, newClaims, ignoreId)
	if err != nil {
		return nil, err
	}
	if forwardedBy != nil {
		return forwardedBy, nil
	}
	if inbound.NodeID == nil && inbound.Protocol == model.TUIC && ignoreId > 0 {
		if self := tuicRelaySelfConflict(inbound, ignoreId); self != "" {
			return nil, common.NewError(self)
		}
		conflict, err := checkTuicRelayCollision(db, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
		conflict, err = checkTuicRelayReverseConflict(db, ignoreId)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
			return conflict, nil
		}
	}

	// A row's port column is not what it binds once it has lane ports, so lane rows are
	// loaded alongside the ones in range and every row is compared by its claims.
	ports := newClaims.sortedPorts()
	var candidates []*model.Inbound
	q := db.Model(model.Inbound{}).Where("(port BETWEEN ? AND ? OR stream_settings LIKE ?)",
		ports[0], ports[len(ports)-1], `%"ports"%`)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	if err := q.Find(&candidates).Error; err != nil || len(candidates) == 0 {
		return nil, err
	}
	onServer, err := inboundsOnServer(db, inbound.NodeID, ignoreId)
	if err != nil {
		return nil, err
	}

	for _, c := range candidates {
		if !onServer(c) {
			continue
		}
		if !listenOverlaps(inboundBindAddr(c), inboundBindAddr(inbound)) {
			continue
		}
		existing := rowPortClaims(c)
		for _, port := range ports {
			shared := existing[port] & newClaims[port]
			if shared == 0 {
				continue
			}
			return &portConflictDetail{
				InboundID:  c.Id,
				Remark:     c.Remark,
				Tag:        c.Tag,
				Listen:     c.Listen,
				Port:       port,
				Transports: shared,
			}, nil
		}
	}
	return nil, nil
}

// amneziawgForwardedPortOwner names the AmneziaWG row on the same host whose peer
// forwards inbound's port -- a bind on every interface that only the AWG side checked.
func amneziawgForwardedPortOwner(db *gorm.DB, inbound *model.Inbound, claims portClaims, ignoreId int) (*portConflictDetail, error) {
	var rows []*model.Inbound
	q := db.Model(model.Inbound{}).Where("protocol = ?", model.AmneziaWG)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	if err := q.Find(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	onServer, err := inboundsOnServer(db, inbound.NodeID, ignoreId)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !onServer(row) {
			continue
		}
		instance, ok := amneziawg.InstanceFromInbound(row)
		if !ok {
			continue
		}
		for _, port := range claims.sortedPorts() {
			email, forwards := amneziawgnet.ForwardedPortOwner(instance, port)
			if !forwards {
				continue
			}
			return &portConflictDetail{
				InboundID: row.Id,
				Remark:    row.Remark,
				Tag:       row.Tag,
				// the forward binds :port on every interface, wherever the
				// candidate asked to listen.
				Listen:      "",
				Port:        port,
				ForwardedBy: email,
				Transports:  claims[port],
			}, nil
		}
	}
	return nil, nil
}

// checkAmneziawgnetSocksConflict checks the embedded relay port each local row reserves.
func checkAmneziawgnetSocksConflict(db *gorm.DB, claims portClaims, ignoreId int) (*portConflictDetail, error) {
	// A disabled row still owns the slot its id derives: SetInboundEnable flips
	// the column with no port check, so enabling it later must not collide.
	var candidates []*model.Inbound
	q := db.Model(model.Inbound{}).Where("protocol = ? AND node_id IS NULL", model.AmneziaWG)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	if err := q.Find(&candidates).Error; err != nil {
		return nil, err
	}
	// The row reserves its slot before its first peer is added.
	for _, c := range candidates {
		relayPort := amneziawgnet.SOCKSPortForInbound(c.Id)
		if claims[relayPort] == 0 {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     "127.0.0.1",
			Port:       relayPort,
			Transports: claims[relayPort],
		}, nil
	}
	return nil, nil
}

// checkAmneziawgnetSocksRelayCollision reports whether id's embedded relay port
// is already claimed by another local AmneziaWG inbound, including disabled rows.
func checkAmneziawgnetSocksRelayCollision(db *gorm.DB, id int) (*portConflictDetail, error) {
	relayPort := amneziawgnet.SOCKSPortForInbound(id)
	var candidates []*model.Inbound
	if err := db.Model(model.Inbound{}).
		Where("protocol = ? AND node_id IS NULL AND id != ?", model.AmneziaWG, id).
		Find(&candidates).Error; err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if amneziawgnet.SOCKSPortForInbound(c.Id) != relayPort {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     "127.0.0.1",
			Port:       relayPort,
			Relay:      true,
			Transports: transportTCP,
		}, nil
	}
	return nil, nil
}

// amneziawgnetSocksSelfConflict: a row's own WireGuard port vs the relay port its
// own id derives -- all three checks below exclude that id, so nothing else does.
func amneziawgnetSocksSelfConflict(inbound *model.Inbound, id int) string {
	if id <= 0 || inbound.NodeID != nil || !listenOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		return ""
	}
	relayPort := amneziawgnet.SOCKSPortForInbound(id)
	if inbound.Port != relayPort {
		return ""
	}
	return fmt.Sprintf("WireGuard port %d is inbound #%d's own SOCKS5 relay port on 127.0.0.1; choose a different WireGuard port",
		relayPort, id)
}

// checkAmneziawgnetSocksReverseConflict mirrors checkAmneziawgnetSocksConflict:
// does id's own derived relay port collide with some other inbound's port.
func checkAmneziawgnetSocksReverseConflict(db *gorm.DB, id int) (*portConflictDetail, error) {
	relayPort := amneziawgnet.SOCKSPortForInbound(id)
	candidates, err := inboundsHoldingPort(db.Model(model.Inbound{}).Where("node_id IS NULL AND id != ?", id), relayPort)
	if err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if !listenOverlaps(loopbackBind, inboundBindAddr(c)) {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     c.Listen,
			Port:       relayPort,
			Relay:      true,
			Transports: transportTCP,
		}, nil
	}
	return relayPortForwardOwner(db, relayPort, id)
}

// relayPortForwardOwner asks the same of the forward listeners, which no port column
// shows: bound on every interface, one would be dialled in Xray's place by id's relay.
func relayPortForwardOwner(db *gorm.DB, relayPort, id int) (*portConflictDetail, error) {
	owner, err := amneziawgForwardedPortOwner(db, &model.Inbound{Port: relayPort}, portClaims{relayPort: transportTCP}, id)
	if err != nil || owner == nil {
		return nil, err
	}
	owner.Relay = true
	owner.Transports = transportTCP
	return owner, nil
}

func checkTuicRelayConflict(db *gorm.DB, claims portClaims, ignoreId int) (*portConflictDetail, error) {
	var candidates []*model.Inbound
	q := db.Model(model.Inbound{}).Where("protocol = ? AND node_id IS NULL", model.TUIC)
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	if err := q.Find(&candidates).Error; err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if _, ok := tuic.InstanceFromInbound(c); !ok {
			continue
		}
		relayPort := tuic.RelayPortForInbound(c.Id)
		if claims[relayPort] == 0 {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     "127.0.0.1",
			Port:       relayPort,
			Transports: claims[relayPort],
		}, nil
	}
	return nil, nil
}

func checkTuicRelayCollision(db *gorm.DB, id int) (*portConflictDetail, error) {
	relayPort := tuic.RelayPortForInbound(id)
	var candidates []*model.Inbound
	if err := db.Model(model.Inbound{}).
		Where("protocol = ? AND node_id IS NULL AND id != ?", model.TUIC, id).
		Find(&candidates).Error; err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if tuic.RelayPortForInbound(c.Id) != relayPort {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     "127.0.0.1",
			Port:       relayPort,
			Relay:      true,
			Transports: transportTCP,
		}, nil
	}
	return nil, nil
}

func tuicRelaySelfConflict(inbound *model.Inbound, id int) string {
	if id <= 0 || inbound.NodeID != nil || !listenOverlaps(loopbackBind, inboundBindAddr(inbound)) {
		return ""
	}
	relayPort := tuic.RelayPortForInbound(id)
	if inbound.Port != relayPort {
		return ""
	}
	return fmt.Sprintf("TUIC port %d is inbound #%d's own internal relay port on 127.0.0.1; choose a different TUIC port",
		relayPort, id)
}

func checkTuicRelayReverseConflict(db *gorm.DB, id int) (*portConflictDetail, error) {
	relayPort := tuic.RelayPortForInbound(id)
	candidates, err := inboundsHoldingPort(db.Model(model.Inbound{}).Where("node_id IS NULL AND id != ?", id), relayPort)
	if err != nil {
		return nil, err
	}
	for _, c := range candidates {
		if !listenOverlaps(loopbackBind, inboundBindAddr(c)) {
			continue
		}
		return &portConflictDetail{
			InboundID:  c.Id,
			Remark:     c.Remark,
			Tag:        c.Tag,
			Listen:     c.Listen,
			Port:       relayPort,
			Relay:      true,
			Transports: transportTCP,
		}, nil
	}
	return relayPortForwardOwner(db, relayPort, id)
}

func baseInboundTag(port int) string {
	return fmt.Sprintf("in-%v", port)
}

func transportTagSuffix(b transportBits) string {
	switch b {
	case transportTCP:
		return "tcp"
	case transportUDP:
		return "udp"
	case transportTCP | transportUDP:
		return "tcpudp"
	}
	return "any"
}

// nodeTagPrefix scopes a tag to one remote node so the same listen+port
// can live on the central panel and on a node without bumping the global
// UNIQUE(inbounds.tag) constraint. nil → "" (local panel).
func nodeTagPrefix(nodeID *int) string {
	if nodeID == nil {
		return ""
	}
	return model.NodeTagPrefix(*nodeID)
}

func composeInboundTag(port int, nodeID *int, bits transportBits) string {
	return nodeTagPrefix(nodeID) + baseInboundTag(port) + "-" + transportTagSuffix(bits)
}

func isAutoGeneratedTag(tag string, port int, nodeID *int, bits transportBits) bool {
	base := composeInboundTag(port, nodeID, bits)
	if tag == base {
		return true
	}
	suffix, ok := strings.CutPrefix(tag, base+"-")
	if !ok || suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *InboundService) generateInboundTag(inbound *model.Inbound, ignoreId int) (string, error) {
	bits := inboundTransports(inbound.Protocol, inbound.StreamSettings, inbound.Settings)
	candidate := composeInboundTag(inbound.Port, inbound.NodeID, bits)
	exists, err := s.tagExists(candidate, inbound.NodeID, ignoreId)
	if err != nil {
		return "", err
	}
	if !exists {
		return candidate, nil
	}

	for i := 2; i < 100; i++ {
		c := fmt.Sprintf("%s-%d", candidate, i)
		exists, err = s.tagExists(c, inbound.NodeID, ignoreId)
		if err != nil {
			return "", err
		}
		if !exists {
			return c, nil
		}
	}
	return "", common.NewError("could not pick a unique inbound tag for port:", inbound.Port)
}

func (s *InboundService) resolveInboundTag(inbound *model.Inbound, ignoreId int) (string, error) {
	if inbound.Tag != "" {
		taken, err := s.tagExists(inbound.Tag, inbound.NodeID, ignoreId)
		if err != nil {
			return "", err
		}
		if !taken {
			return inbound.Tag, nil
		}
	}
	return s.generateInboundTag(inbound, ignoreId)
}

// tagExists looks for tag here and, when an inbound of a node takes it, for the tag a push asks for there.
func (s *InboundService) tagExists(tag string, nodeID *int, ignoreId int) (bool, error) {
	reserved, err := templateInboundTags()
	if err != nil {
		return false, err
	}
	if _, exists := reserved[tag]; exists {
		return true, nil
	}
	db := database.GetDB()
	q := db.Model(model.Inbound{}).Where("tag = ?", tag)
	var kept int64
	if err := db.Model(model.Inbound{}).Where("id = ? AND tag = ?", ignoreId, tag).Count(&kept).Error; err != nil {
		return false, err
	}
	if nodeID != nil && kept == 0 {
		prefix := nodeTagPrefix(nodeID)
		onNode := []string{prefix + strings.TrimPrefix(tag, prefix)}
		if plain := strings.TrimPrefix(tag, prefix); !strings.HasPrefix(plain, prefix) {
			onNode = append(onNode, plain)
		}
		q = db.Model(model.Inbound{}).Where("tag = ? OR node_id = ? AND tag IN ?", tag, *nodeID, onNode)
	}
	if ignoreId > 0 {
		q = q.Where("id != ?", ignoreId)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func templateInboundTags() (map[string]struct{}, error) {
	raw, err := (&SettingService{}).GetXrayConfigTemplate()
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Inbounds []struct {
			Tag string `json:"tag"`
		} `json:"inbounds"`
		API struct {
			Tag string `json:"tag"`
		} `json:"api"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, err
	}
	tags := map[string]struct{}{"api": {}}
	if cfg.API.Tag != "" {
		tags[cfg.API.Tag] = struct{}{}
	}
	for _, inbound := range cfg.Inbounds {
		if inbound.Tag != "" {
			tags[inbound.Tag] = struct{}{}
		}
	}
	return tags, nil
}
