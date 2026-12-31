package rules

import (
	"bytes"
	"crypto/rsa"
	"encoding/binary"
	"maps"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// maxPrincipals is the most principals a host certificate can have,
	// as in OpenSSH. A certificate with more does not parse.
	maxPrincipals = 256
	// minRSABits is the smallest RSA CA key, as in OpenSSH.
	minRSABits = 1024
)

// caAlgorithms are the CA signature algorithms a host certificate can
// use. This is the OpenSSH default for CASignatureAlgorithms without the
// webauthn one, which x/crypto cannot verify.
var caAlgorithms = map[string]bool{
	ssh.KeyAlgoED25519:        true,
	ssh.KeyAlgoECDSA256:       true,
	ssh.KeyAlgoECDSA384:       true,
	ssh.KeyAlgoECDSA521:       true,
	ssh.KeyAlgoSKED25519:      true,
	ssh.KeyAlgoSKECDSA256:     true,
	ssh.KeyAlgoRSASHA512:      true,
	ssh.KeyAlgoRSASHA256:      true,
	ssh.KeyAlgoMLDSA44Ed25519: true,
}

// Check names the first host certificate check that failed, for a
// cert-invalid line.
type Check string

const (
	CheckType           Check = "type"
	CheckCAAlgorithm    Check = "ca-algorithm"
	CheckCAKey          Check = "ca-key"
	CheckCASignature    Check = "ca-signature"
	CheckNotYetValid    Check = "not-yet-valid"
	CheckExpired        Check = "expired"
	CheckNoPrincipals   Check = "no-principals"
	CheckPrincipal      Check = "principal"
	CheckCriticalOption Check = "critical-option"
)

// certCheck holds the result of the checks that do not depend on the
// host. Only the principal check does.
type certCheck struct {
	cert *ssh.Certificate
	// pre is the first failed check before the principal check, or "".
	pre Check
	// critical is true when the certificate has critical options.
	critical bool
}

// checkCert runs the host certificate checks that do not depend on the
// host, in the order of the spec. blob is the certificate as sent and
// now the host clock at bind time.
func checkCert(cert *ssh.Certificate, blob []byte, now time.Time) certCheck {
	cc := certCheck{cert: cert, critical: len(cert.CriticalOptions) > 0}
	switch {
	case cert.CertType != ssh.HostCert:
		cc.pre = CheckType
	case !caAlgorithms[cert.Signature.Format]:
		cc.pre = CheckCAAlgorithm
	case !caKeyOK(cert.SignatureKey):
		cc.pre = CheckCAKey
	case !verifyCA(cert, blob):
		cc.pre = CheckCASignature
	default:
		cc.pre = checkTime(cert, now)
		if cc.pre == "" && len(cert.ValidPrincipals) == 0 {
			cc.pre = CheckNoPrincipals
		}
	}
	return cc
}

// forHost returns the first failed check for host, or "" when the
// certificate is valid for it. host is the host of the entry, without
// port.
func (cc certCheck) forHost(host string) Check {
	if cc.pre != "" {
		return cc.pre
	}
	if !slices.ContainsFunc(cc.cert.ValidPrincipals, func(p string) bool { return MatchPattern(p, host) }) {
		return CheckPrincipal
	}
	if cc.critical {
		return CheckCriticalOption
	}
	return ""
}

// caKeyOK reports false for an RSA CA key under 1024 bits.
func caKeyOK(k ssh.PublicKey) bool {
	ck, ok := k.(ssh.CryptoPublicKey)
	if !ok {
		return true
	}
	if rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok {
		return rk.N.BitLen() >= minRSABits
	}
	return true
}

// checkTime checks the validity window against the host clock. A valid
// before with all bits set means forever. Any other value of 2^63 or more
// counts as expired. A valid after of 2^63 or more is never reached.
func checkTime(cert *ssh.Certificate, now time.Time) Check {
	t := now.Unix()
	if after := int64(cert.ValidAfter); after < 0 || t < after {
		return CheckNotYetValid
	}
	if cert.ValidBefore == ssh.CertTimeInfinity {
		return ""
	}
	if before := int64(cert.ValidBefore); before < 0 || t >= before {
		return CheckExpired
	}
	return ""
}

// verifyCA checks the CA signature over the certificate as sent. The
// signature is the last field of blob, all bytes before it are signed.
func verifyCA(cert *ssh.Certificate, blob []byte) bool {
	sig := ssh.Marshal(cert.Signature)
	field := binary.BigEndian.AppendUint32(nil, uint32(len(sig)))
	field = append(field, sig...)
	if !bytes.HasSuffix(blob, field) {
		return false
	}
	signed := blob[:len(blob)-len(field)]
	if cert.SignatureKey.Verify(signed, cert.Signature) == nil {
		return true
	}
	switch cert.SignatureKey.Type() {
	case ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256:
		return verifySKWithoutPresence(cert)
	}
	return false
}

// verifySKWithoutPresence checks the signature of a security key CA
// without the user presence flag, like OpenSSH. Verify in x/crypto
// requires the flag. Only CertChecker.CheckCert skips it, and it also
// checks the time, the principals and the critical options. So the
// checker gets a clock, a principal and options that pass. CheckCert
// signs a fresh encoding of the certificate, not the blob as sent. That
// differs only for odd encodings, which then fail.
func verifySKWithoutPresence(cert *ssh.Certificate) bool {
	after := int64(cert.ValidAfter)
	before := int64(cert.ValidBefore)
	if after < 0 || cert.ValidBefore != ssh.CertTimeInfinity && (before < 0 || before <= after) {
		// No clock is in the window. The time check fails for every
		// clock, so the certificate is invalid anyway. Leave the deny
		// to that check.
		return true
	}
	if len(cert.ValidPrincipals) == 0 {
		// CheckCert needs a principal. The principals check denies the
		// certificate anyway.
		return true
	}
	c := &ssh.CertChecker{
		SupportedCriticalOptions: slices.Collect(maps.Keys(cert.CriticalOptions)),
		Clock:                    func() time.Time { return time.Unix(after, 0) },
	}
	return c.CheckCert(cert.ValidPrincipals[0], cert) == nil
}
