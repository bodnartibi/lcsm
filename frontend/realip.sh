#!/bin/sh
# Run by the nginx image before nginx starts (/docker-entrypoint.d/).
# Behind a proxy (lcsc's HTTPS gateway), LCSM_TRUSTED_PROXIES lists its
# addresses: the viewer's address is then the one it passes on, so the
# chat's limit counts each viewer, not the proxy.
set -eu
out=/etc/nginx/lcsm-realip.conf
: >"$out"
[ -n "${LCSM_TRUSTED_PROXIES:-}" ] || exit 0
for a in $(printf '%s' "$LCSM_TRUSTED_PROXIES" | tr ',' ' '); do
    printf '%s\n' "$a" | grep -Eq '^[0-9A-Fa-f:.]+(/[0-9]{1,3})?$' ||
        { echo "LCSM_TRUSTED_PROXIES: $a is not an IP address or CIDR range" >&2; exit 1; }
    printf 'set_real_ip_from %s;\n' "$a" >>"$out"
done
printf 'real_ip_header X-Forwarded-For;\n' >>"$out"
