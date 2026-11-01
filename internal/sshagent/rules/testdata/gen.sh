#!/bin/sh
# Makes the test keys and host certificates with ssh-keygen. Run it with
# "mise run gen-test-certs" and commit the result. Tests read the files
# and do not need ssh-keygen.
#
# Only public keys, the host private keys and the certificates are kept.
# The CA private keys are thrown away.
#
# The host private keys host and host2 are throwaway test keys, not
# secrets. They exist only to sign test data.
set -eu

out=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"

key() {
	ssh-keygen -q -N '' -C '' "$@"
}

# cert NAME CA OPTIONS... signs the host key with CA and writes
# NAME-cert.pub.
cert() {
	name=$1
	ca=$2
	shift 2
	cp host.pub "$name.pub"
	ssh-keygen -q -s "$ca" -I test "$@" "$name.pub"
	cp "$name-cert.pub" "$out/"
}

key -t ed25519 -f host
key -t ed25519 -f host2
key -t ed25519 -f ca_ed25519
key -t ed25519 -f ca_other
key -t ecdsa -b 256 -f ca_p256
key -t ecdsa -b 384 -f ca_p384
key -t ecdsa -b 521 -f ca_p521
key -t rsa -b 3072 -f ca_rsa
key -t rsa -b 1024 -f ca_rsa1024

for f in host host.pub host2 host2.pub ca_ed25519.pub ca_other.pub ca_p256.pub ca_p384.pub ca_p521.pub ca_rsa.pub ca_rsa1024.pub; do
	cp "$f" "$out/"
done

p=build.example.com
win=20250101000000Z:20350101000000Z

cert ed25519 ca_ed25519 -h -n $p -V $win
cert p256 ca_p256 -h -n $p
cert p384 ca_p384 -h -n $p
cert p521 ca_p521 -h -n $p
cert rsa-sha2-512 ca_rsa -t rsa-sha2-512 -h -n $p
cert rsa-sha2-256 ca_rsa -t rsa-sha2-256 -h -n $p
cert ssh-rsa ca_rsa -t ssh-rsa -h -n $p
cert rsa1024 ca_rsa1024 -t rsa-sha2-512 -h -n $p
cert other-ca ca_other -h -n $p
cert user ca_ed25519 -n $p
cert no-principals ca_ed25519 -h
cert star ca_ed25519 -h -n '*'
cert wildcard ca_ed25519 -h -n '*.example.com,?uild.test.example.com'
cert upper ca_ed25519 -h -n BUILD.example.com
cert multi ca_ed25519 -h -n build.example.com,test.example.com,web.example.com
cert critical ca_ed25519 -h -n $p -O critical:test@example.com=1
cert extension ca_ed25519 -h -n $p -O extension:test@example.com=1
cert far ca_ed25519 -h -n $p -V 0x1:0x8000000000000000

cp host2.pub other.pub
ssh-keygen -q -s ca_ed25519 -I test -h -n $p other.pub
cp other-cert.pub "$out/host2-cert.pub"
