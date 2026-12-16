package exitpolicy

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"

	ip2proxy "github.com/ip2location/ip2proxy-go/v4"
)

// IPClassification is diagnostic data from a local IP2Proxy BIN. It is never
// used as location evidence for network admission or exit rules.
type IPClassification struct {
	NetworkDetails
	CountryCode string `json:"country_code,omitempty"`
	UsageType   string `json:"usage_type,omitempty"`
	ProxyType   string `json:"proxy_type,omitempty"`
}

// The IP2Proxy SDK writes package-level IPv6 bounds while opening a database.
// Serialize its opens and queries, including requests from different profiles.
var ip2proxyMu sync.Mutex

type ip2proxyReader struct {
	*os.File
	ctx       context.Context
	readsLeft int
}

func (r *ip2proxyReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.readsLeft == 0 {
		return 0, errors.New("IP2Proxy lookup exceeded its read limit")
	}
	r.readsLeft--
	return r.File.ReadAt(p, off)
}

// LookupIPClassification returns the fields available for the measured IP.
// Missing, unreadable, or unsupported databases leave the diagnostics unknown.
func LookupIPClassification(ctx context.Context, path, ip string) *IPClassification {
	address, err := netip.ParseAddr(ip)
	if err != nil || !address.IsGlobalUnicast() || address.IsPrivate() {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()

	// Check the product and column layout before the SDK indexes its field
	// tables. PX1–PX12 layouts are supported by the pinned SDK.
	var header [64]byte
	columns := [...]byte{0, 2, 3, 5, 6, 7, 8, 10, 11, 12, 12, 13, 14}
	if _, err := file.ReadAt(header[:], 0); err != nil ||
		header[29] != 2 || header[0] == 0 || int(header[0]) >= len(columns) || header[1] != columns[header[0]] {
		return nil
	}

	ip2proxyMu.Lock()
	defer ip2proxyMu.Unlock()
	// A malformed index must not keep the SDK's binary search running. A
	// valid lookup needs at most 32 search steps and a few field reads.
	db, err := ip2proxy.OpenDBWithReader(&ip2proxyReader{File: file, ctx: ctx, readsLeft: 128})
	if err != nil {
		return nil
	}
	record, err := db.GetAll(address.Unmap().String())
	if err != nil || record.IsProxy < 0 {
		return nil
	}
	result := IPClassification{
		NetworkDetails: NetworkDetails{
			ASN:          asnValue(record.Asn),
			Organization: networkName(record.As),
			ISP:          networkName(record.Isp),
		},
		CountryCode: dbCode(record.CountryShort, 2),
		UsageType:   dbUsageType(record.UsageType),
		ProxyType:   dbCode(record.ProxyType, 3),
	}
	if result == (IPClassification{}) {
		return nil
	}
	result.Source = "IP2Proxy"
	return &result
}

func dbUsageType(value string) string {
	value = strings.TrimSpace(value)
	switch value {
	case "ISP/MOB", "SES/AIC":
		return value
	default:
		return dbCode(value, 3)
	}
}

func dbCode(value string, size int) string {
	value = strings.TrimSpace(value)
	if len(value) != size || strings.IndexFunc(value, func(r rune) bool { return r < 'A' || r > 'Z' }) != -1 {
		return ""
	}
	return value
}
