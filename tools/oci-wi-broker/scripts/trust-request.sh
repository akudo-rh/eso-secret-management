#!/usr/bin/env bash
# Writes the body of the Identity Propagation Trust (request.json) to stdout.
#
#   tools/oci-wi-broker/scripts/trust-request.sh <OAUTH_CLIENT_ID> [TRUST_NAME] > request.json
#
# It reads the cluster with `oc` (logged in as a cluster admin) and changes
# nothing: it mints a short-lived token for the "default" SA in the "default"
# namespace only to learn the issuer and the signing key ID (kid), then turns
# that key from the JWKS into a PEM public key. The token is not printed.
# Needs oc and python3 (the OCI CLI already depends on python3).
set -euo pipefail

client_id=${1:?usage: $0 <OAUTH_CLIENT_ID> [TRUST_NAME]}
trust_name=${2:-openshift-oci-wi-broker}

token_request='{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","spec":{"expirationSeconds":600}}'
token_json=$(oc create --raw /api/v1/namespaces/default/serviceaccounts/default/token -f - <<<"$token_request")
jwks=$(oc get --raw /openid/v1/jwks)

TOKEN_JSON=$token_json JWKS=$jwks CLIENT_ID=$client_id TRUST_NAME=$trust_name python3 -I - <<'PY'
import base64, json, os, sys

def b64url(s):
    return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))

def der_len(n):
    if n < 0x80:
        return bytes([n])
    b = n.to_bytes((n.bit_length() + 7) // 8, "big")
    return bytes([0x80 | len(b)]) + b

def tlv(tag, body):
    return bytes([tag]) + der_len(len(body)) + body

def der_int(b):
    b = b.lstrip(b"\x00") or b"\x00"
    if b[0] & 0x80:
        b = b"\x00" + b
    return tlv(0x02, b)

token = json.loads(os.environ["TOKEN_JSON"])["status"]["token"]
header_b64, payload_b64, _ = token.split(".")
kid = json.loads(b64url(header_b64))["kid"]
issuer = json.loads(b64url(payload_b64))["iss"]

keys = [k for k in json.loads(os.environ["JWKS"])["keys"] if k.get("kid") == kid]
if len(keys) != 1 or keys[0].get("kty") != "RSA":
    sys.exit("signing key %s not found as an RSA key in /openid/v1/jwks" % kid)
n, e = b64url(keys[0]["n"]), b64url(keys[0]["e"])

rsa_alg = bytes.fromhex("300d06092a864886f70d0101010500")  # rsaEncryption, NULL
spki = tlv(0x30, rsa_alg + tlv(0x03, b"\x00" + tlv(0x30, der_int(n) + der_int(e))))
b64 = base64.b64encode(spki).decode()
pem = "-----BEGIN PUBLIC KEY-----\n" + "\n".join(b64[i:i + 64] for i in range(0, len(b64), 64)) + "\n-----END PUBLIC KEY-----"

bits = int.from_bytes(n, "big").bit_length()
print("issuer=%s kid=%s key_bits=%d" % (issuer, kid, bits), file=sys.stderr)
json.dump({
    "name": os.environ["TRUST_NAME"],
    "issuer": issuer,
    "publicCertificate": pem,
    "type": "JWT",
    "subjectType": "Resource",
    "active": True,
    "allowImpersonation": True,
    "impersonatingResource": "k8sworkload",
    "schemas": ["urn:ietf:params:scim:schemas:oracle:idcs:IdentityPropagationTrust"],
    "oauthClients": [os.environ["CLIENT_ID"]],
    "claimPropagations": ["ext_iss"],
}, sys.stdout, indent=2)
print()
PY
