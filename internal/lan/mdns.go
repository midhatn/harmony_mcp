package lan

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	mdnsServiceType = "_mcp._tcp.local."
	mdnsEnumType    = "_services._dns-sd._udp.local."
	mdnsAddrStr     = "224.0.0.251:5353"

	dnsTypeA   uint16 = 1
	dnsTypePTR uint16 = 12
	dnsTypeTXT uint16 = 16
	dnsTypeSRV uint16 = 33
	dnsTypeANY uint16 = 255

	dnsClassIN         uint16 = 1
	dnsClassCacheFlush uint16 = 0x8001
)

// MDNSOptions configures a zero-dependency RFC 6762 / DNS-SD _mcp._tcp.local. advertiser.
type MDNSOptions struct {
	InstanceName string   // e.g. "my-pc"
	HostName     string   // e.g. "my-pc" (without .local.)
	Port         int      // TCP port (e.g. 8765)
	IPs          []net.IP // IPv4 LAN addresses to advertise
	TXT          []string // TXT key=value records
}

// MDNSAdvertiser announces and responds to _mcp._tcp.local. mDNS queries over UDP multicast.
type MDNSAdvertiser struct {
	opts   MDNSOptions
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

// StartMDNS starts announcing the _mcp._tcp.local. service on the local LAN via stdlib UDP multicast.
func StartMDNS(opts MDNSOptions) (*MDNSAdvertiser, error) {
	if opts.Port <= 0 || opts.Port > 65535 {
		return nil, fmt.Errorf("invalid mDNS port %d", opts.Port)
	}
	if strings.TrimSpace(opts.HostName) == "" {
		h, _ := os.Hostname()
		if h == "" {
			h = "harmony-mcp"
		}
		opts.HostName = strings.Split(h, ".")[0]
	}
	opts.HostName = sanitizeMDNSLabel(opts.HostName)
	if strings.TrimSpace(opts.InstanceName) == "" {
		opts.InstanceName = "harmony-" + opts.HostName
	}
	if len(opts.IPs) == 0 {
		opts.IPs = PrivateLANIPs()
	}

	ctx, cancel := context.WithCancel(context.Background())
	adv := &MDNSAdvertiser{
		opts:   opts,
		cancel: cancel,
	}

	// Send initial unsolicited mDNS announcement packets immediately.
	announcePkt := BuildAnnouncementPacket(opts, 120)
	_ = sendMDNSMulticast(announcePkt)

	adv.wg.Add(1)
	go func() {
		defer adv.wg.Done()
		adv.serveLoop(ctx, announcePkt)
	}()

	return adv, nil
}

// Close sends a TTL=0 mDNS goodbye packet and stops the listener goroutine.
func (a *MDNSAdvertiser) Close() error {
	a.once.Do(func() {
		a.cancel()
		goodbye := BuildAnnouncementPacket(a.opts, 0)
		_ = sendMDNSMulticast(goodbye)
		a.wg.Wait()
	})
	return nil
}

func (a *MDNSAdvertiser) serveLoop(ctx context.Context, announcePkt []byte) {
	// Follow-up burst announcement per RFC 6762 section 8.3.
	select {
	case <-time.After(300 * time.Millisecond):
		_ = sendMDNSMulticast(announcePkt)
	case <-ctx.Done():
		return
	}

	// Periodic unsolicited re-announcement so clients that missed initial probes see the service.
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	conn := openMDNSListener()
	if conn != nil {
		defer conn.Close()
		go func() {
			<-ctx.Done()
			_ = conn.Close()
		}()
		buf := make([]byte, 4096)
		var lastMulticast time.Time
		lastUnicast := make(map[string]time.Time)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, src, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				select {
				case <-ticker.C:
					_ = sendMDNSMulticast(announcePkt)
					lastMulticast = time.Now()
				default:
				}
				continue
			}
			if n >= 12 && MatchesQuery(buf[:n], a.opts) {
				now := time.Now()
				// RFC 6762 Section 6: at least 1s between multicast responses to prevent amplification.
				if now.Sub(lastMulticast) >= time.Second {
					_ = sendMDNSMulticast(announcePkt)
					lastMulticast = now
				}
				// Rate-limit legacy unicast replies per LAN source IP (1s interval) and reject non-LAN / carrier CGNAT sources.
				if src != nil && src.Port != 5353 && IsPrivateLANIP(src.IP) {
					key := src.IP.String()
					if now.Sub(lastUnicast[key]) >= time.Second {
						if len(lastUnicast) > 256 {
							for k, ts := range lastUnicast {
								if now.Sub(ts) > 10*time.Second {
									delete(lastUnicast, k)
								}
							}
						}
						lastUnicast[key] = now
						_, _ = conn.WriteToUDP(announcePkt, src)
					}
				}
			}
		}
	}

	// Fallback announce-only loop if OS disallowed binding UDP 5353.
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = sendMDNSMulticast(announcePkt)
		}
	}
}

func openMDNSListener() *net.UDPConn {
	maddr, err := net.ResolveUDPAddr("udp4", mdnsAddrStr)
	if err != nil {
		return nil
	}
	lc := net.ListenConfig{Control: mdnsReuseControl}
	pc, err := lc.ListenPacket(context.Background(), "udp4", ":5353")
	if err == nil {
		if uc, ok := pc.(*net.UDPConn); ok {
			_ = joinMDNSGroup(uc, maddr.IP)
			return uc
		}
		_ = pc.Close()
	}
	// Fallback to standard ListenMulticastUDP.
	uc, err := net.ListenMulticastUDP("udp4", nil, maddr)
	if err != nil {
		return nil
	}
	return uc
}

func sendMDNSMulticast(pkt []byte) error {
	dst, err := net.ResolveUDPAddr("udp4", mdnsAddrStr)
	if err != nil {
		return err
	}
	c, err := net.DialUDP("udp4", nil, dst)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write(pkt)
	return err
}

// BuildAnnouncementPacket builds an RFC 6762 DNS response advertising _mcp._tcp.local.
func BuildAnnouncementPacket(opts MDNSOptions, ttl uint32) []byte {
	hostFQDN := sanitizeMDNSLabel(opts.HostName) + ".local."
	instFQDN := sanitizeMDNSLabel(opts.InstanceName) + "." + mdnsServiceType

	var ipv4s []net.IP
	for _, ip := range opts.IPs {
		if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() {
			ipv4s = append(ipv4s, v4)
		}
	}

	// Answers: service-enum PTR, _mcp._tcp PTR, SRV, TXT, plus one A record per LAN IPv4.
	ansCount := uint16(4 + len(ipv4s))

	var buf bytes.Buffer
	// 12-byte DNS header: ID=0, Flags=0x8400 (QR=1, AA=1), QDCOUNT=0, ANCOUNT, NSCOUNT=0, ARCOUNT=0
	_ = binary.Write(&buf, binary.BigEndian, uint16(0))
	_ = binary.Write(&buf, binary.BigEndian, uint16(0x8400))
	_ = binary.Write(&buf, binary.BigEndian, uint16(0))
	_ = binary.Write(&buf, binary.BigEndian, ansCount)
	_ = binary.Write(&buf, binary.BigEndian, uint16(0))
	_ = binary.Write(&buf, binary.BigEndian, uint16(0))

	// 1. PTR _services._dns-sd._udp.local. -> _mcp._tcp.local.
	writeRR(&buf, mdnsEnumType, dnsTypePTR, dnsClassIN, ttl, encodeDNSName(mdnsServiceType))

	// 2. PTR _mcp._tcp.local. -> <instance>._mcp._tcp.local.
	writeRR(&buf, mdnsServiceType, dnsTypePTR, dnsClassIN, ttl, encodeDNSName(instFQDN))

	// 3. SRV <instance>._mcp._tcp.local. -> 0 0 <port> <host>.local.
	var srvData bytes.Buffer
	_ = binary.Write(&srvData, binary.BigEndian, uint16(0)) // priority
	_ = binary.Write(&srvData, binary.BigEndian, uint16(0)) // weight
	_ = binary.Write(&srvData, binary.BigEndian, uint16(opts.Port))
	srvData.Write(encodeDNSName(hostFQDN))
	writeRR(&buf, instFQDN, dnsTypeSRV, dnsClassCacheFlush, ttl, srvData.Bytes())

	// 4. TXT <instance>._mcp._tcp.local.
	writeRR(&buf, instFQDN, dnsTypeTXT, dnsClassCacheFlush, ttl, encodeTXTRecords(opts.TXT))

	// 5. A <host>.local. -> IPv4
	for _, v4 := range ipv4s {
		writeRR(&buf, hostFQDN, dnsTypeA, dnsClassCacheFlush, ttl, v4)
	}

	return buf.Bytes()
}

// MatchesQuery reports whether raw DNS packet pkt is a query interested in our _mcp._tcp service or host.
func MatchesQuery(pkt []byte, opts MDNSOptions) bool {
	if len(pkt) < 12 {
		return false
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	if flags&0x8000 != 0 {
		return false // response, not query
	}
	qdCount := int(binary.BigEndian.Uint16(pkt[4:6]))
	if qdCount == 0 {
		return false
	}

	hostFQDN := strings.ToLower(sanitizeMDNSLabel(opts.HostName) + ".local.")
	instFQDN := strings.ToLower(sanitizeMDNSLabel(opts.InstanceName) + "." + mdnsServiceType)

	off := 12
	for i := 0; i < qdCount && off < len(pkt); i++ {
		qname, nextOff, ok := decodeDNSName(pkt, off)
		if !ok || nextOff+4 > len(pkt) {
			return false
		}
		qtype := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
		off = nextOff + 4
		qlow := strings.ToLower(qname)

		switch {
		case qlow == mdnsServiceType && (qtype == dnsTypePTR || qtype == dnsTypeANY):
			return true
		case qlow == mdnsEnumType && (qtype == dnsTypePTR || qtype == dnsTypeANY):
			return true
		case qlow == instFQDN && (qtype == dnsTypeSRV || qtype == dnsTypeTXT || qtype == dnsTypeANY):
			return true
		case qlow == hostFQDN && (qtype == dnsTypeA || qtype == dnsTypeANY):
			return true
		}
	}
	return false
}

func writeRR(buf *bytes.Buffer, name string, rrType, rrClass uint16, ttl uint32, rdata []byte) {
	buf.Write(encodeDNSName(name))
	_ = binary.Write(buf, binary.BigEndian, rrType)
	_ = binary.Write(buf, binary.BigEndian, rrClass)
	_ = binary.Write(buf, binary.BigEndian, ttl)
	_ = binary.Write(buf, binary.BigEndian, uint16(len(rdata)))
	buf.Write(rdata)
}

func truncateUTF8MaxBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func encodeDNSName(fqdn string) []byte {
	var b bytes.Buffer
	trimmed := strings.TrimSuffix(fqdn, ".")
	if trimmed != "" {
		for _, lbl := range strings.Split(trimmed, ".") {
			lbl = truncateUTF8MaxBytes(lbl, 63)
			b.WriteByte(byte(len(lbl)))
			b.WriteString(lbl)
		}
	}
	b.WriteByte(0)
	return b.Bytes()
}

func encodeTXTRecords(entries []string) []byte {
	if len(entries) == 0 {
		return []byte{0}
	}
	var b bytes.Buffer
	for _, entry := range entries {
		entry = truncateUTF8MaxBytes(entry, 255)
		b.WriteByte(byte(len(entry)))
		b.WriteString(entry)
	}
	return b.Bytes()
}

func decodeDNSName(pkt []byte, offset int) (string, int, bool) {
	var labels []string
	origNext := -1
	cur := offset
	for steps := 0; steps < 64 && cur < len(pkt); steps++ {
		l := int(pkt[cur])
		if l == 0 {
			if origNext < 0 {
				origNext = cur + 1
			}
			return strings.Join(labels, ".") + ".", origNext, true
		}
		if l&0xC0 == 0xC0 {
			if cur+1 >= len(pkt) {
				return "", 0, false
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3FFF)
			if origNext < 0 {
				origNext = cur + 2
			}
			cur = ptr
			continue
		}
		cur++
		if cur+l > len(pkt) {
			return "", 0, false
		}
		labels = append(labels, string(pkt[cur:cur+l]))
		cur += l
	}
	return "", 0, false
}

func sanitizeMDNSLabel(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "harmony-mcp"
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}
