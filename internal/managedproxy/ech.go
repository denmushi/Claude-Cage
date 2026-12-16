package managedproxy

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
)

const echConfigVersion = 0xfe0d

var errMalformedECHConfigList = errors.New("ech-opts.config 不是有效的 ECHConfigList，请向服务商获取有效的 ECH 配置，或关闭该节点的 ech-opts")

// checkECHOptions rejects an explicit ECHConfigList that the core's TLS stack
// would refuse at every handshake with "EncryptedClientHelloConfigList
// contains no valid configs". It applies the same per-config filter as Go's
// crypto/tls: the current version, a valid DNS public_name and no mandatory
// extension. Without an explicit list the core looks up ECH in DNS.
func checkECHOptions(p map[string]any) error {
	if err := normalizeImportKeys(p, "ech-opts"); err != nil {
		return err
	}
	raw, exists := p["ech-opts"]
	if !exists || raw == nil {
		return nil
	}
	opts, ok := raw.(map[string]any)
	if !ok {
		return errors.New("节点字段 ech-opts 必须是映射")
	}
	if err := normalizeImportKeys(opts, "enable", "config"); err != nil {
		return err
	}
	if enabled, _ := opts["enable"].(bool); !enabled {
		return nil
	}
	config, _ := opts["config"].(string)
	if strings.TrimSpace(config) == "" {
		return nil
	}
	list, err := base64.StdEncoding.DecodeString(config)
	if err != nil {
		return errors.New("ech-opts.config 不是有效的 Base64 编码，请向服务商获取有效的 ECH 配置，或关闭该节点的 ech-opts")
	}
	usable, err := usableECHConfigs(list)
	if err != nil {
		return err
	}
	if usable == 0 {
		return errors.New("ech-opts.config 中没有可用的 ECH 配置（public_name 为空或不是有效域名，或版本、扩展不受支持），握手必然失败；请向服务商获取有效的 ECH 配置，或关闭该节点的 ech-opts")
	}
	return nil
}

func usableECHConfigs(list []byte) (int, error) {
	if len(list) < 2 || int(binary.BigEndian.Uint16(list)) != len(list)-2 {
		return 0, errMalformedECHConfigList
	}
	rest := echReader(list[2:])
	usable := 0
	for len(rest) > 0 {
		version, ok := rest.uint16()
		if !ok {
			return 0, errMalformedECHConfigList
		}
		body, ok := rest.prefixed16()
		if !ok {
			return 0, errMalformedECHConfigList
		}
		if version != echConfigVersion {
			continue
		}
		valid, ok := usableECHConfig(body)
		if !ok {
			return 0, errMalformedECHConfigList
		}
		if valid {
			usable++
		}
	}
	return usable, nil
}

// usableECHConfig reports whether one ECHConfigContents is usable; ok is
// false when it is malformed.
func usableECHConfig(body echReader) (valid, ok bool) {
	var publicName, extensions echReader
	if _, ok = body.take(1); !ok { // config_id
		return false, false
	}
	if _, ok = body.uint16(); !ok { // kem_id
		return false, false
	}
	if _, ok = body.prefixed16(); !ok { // public_key
		return false, false
	}
	suites, ok := body.prefixed16()
	if !ok || len(suites)%4 != 0 {
		return false, false
	}
	if _, ok = body.take(1); !ok { // maximum_name_length
		return false, false
	}
	if publicName, ok = body.prefixed8(); !ok {
		return false, false
	}
	if extensions, ok = body.prefixed16(); !ok {
		return false, false
	}
	valid = validECHPublicName(string(publicName))
	for len(extensions) > 0 {
		kind, ok := extensions.uint16()
		if !ok {
			return false, false
		}
		if _, ok = extensions.prefixed16(); !ok {
			return false, false
		}
		// Go's TLS supports no ECH extension and skips configs with a
		// mandatory one.
		if kind&0x8000 != 0 {
			valid = false
		}
	}
	return valid, true
}

// validECHPublicName matches validDNSName in Go's crypto/tls.
func validECHPublicName(name string) bool {
	if len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) <= 1 {
		return false
	}
	for _, label := range labels {
		if label == "" {
			return false
		}
		for i, r := range label {
			if r == '-' && (i == 0 || i == len(label)-1) {
				return false
			}
			if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' {
				return false
			}
		}
	}
	return true
}

type echReader []byte

func (r *echReader) take(n int) (echReader, bool) {
	if len(*r) < n {
		return nil, false
	}
	out := (*r)[:n]
	*r = (*r)[n:]
	return out, true
}

func (r *echReader) uint16() (uint16, bool) {
	b, ok := r.take(2)
	if !ok {
		return 0, false
	}
	return binary.BigEndian.Uint16(b), true
}

func (r *echReader) prefixed8() (echReader, bool) {
	n, ok := r.take(1)
	if !ok {
		return nil, false
	}
	return r.take(int(n[0]))
}

func (r *echReader) prefixed16() (echReader, bool) {
	n, ok := r.uint16()
	if !ok {
		return nil, false
	}
	return r.take(int(n))
}
