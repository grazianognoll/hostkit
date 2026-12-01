"""Keep the pinned DMS FILE provisioner safe on a shared mail server."""

from pathlib import Path


def rewrite(path, replacements):
    file = Path(path)
    source = file.read_text()
    for before, after in replacements:
        if source.count(before) != 1:
            raise SystemExit(f"Review HostKit's DMS patch against {path}: {before}")
        source = source.replace(before, after)
    file.write_text(source)


# DMS generates synthetic userdb records for alias recipient quota checks.
# Use an exact account lookup and a disabled password for each synthetic user.
rewrite("/usr/local/bin/helpers/accounts.sh", [
    ('if grep -q "${FQUN}" "${DATABASE_ACCOUNTS}"; then',
     """if awk -F '|' -v account="${FQUN}" '
       tolower($1) == tolower(account) { found = 1; exit }
       END { exit !found }
     ' "${DATABASE_ACCOUNTS}"; then"""),
    ('if [[ -z ${REAL_FQUN} ]] || ! grep -q "${REAL_FQUN}" "${DATABASE_ACCOUNTS}"; then',
     'if [[ -z ${REAL_FQUN} ]]; then'),
    ('grep "${REAL_FQUN}" "${DATABASE_ACCOUNTS}"',
     """awk -F '|' -v account="${REAL_FQUN}" 'tolower($1) == tolower(account) { print; exit }' "${DATABASE_ACCOUNTS}" """.rstrip()),
    ('"${ALIAS}:${REAL_ACC[1]}:',
     '"${ALIAS}:{BLF-CRYPT}!:'),
    ('grep -i "${MAIL_ACCOUNT}:" /tmp/docker-mailserver/dovecot-quotas.cf',
     """awk -F ':' -v account="${MAIL_ACCOUNT}" 'tolower($1) == tolower(account) { print; exit }' /tmp/docker-mailserver/dovecot-quotas.cf"""),
])

# On submission require the authenticated mailbox to match the envelope sender.
# An alias destination is a delivery target, with no grant to send as its source.
rewrite("/usr/local/bin/setup.d/security/spoofing.sh", [
    ("""      if [[ -f /etc/postfix/regexp ]]; then
        postconf 'smtpd_sender_login_maps = unionmap:{ texthash:/etc/postfix/virtual, hash:/etc/aliases, pcre:/etc/postfix/maps/sender_login_maps.pcre, pcre:/etc/postfix/regexp }'
      else
        postconf 'smtpd_sender_login_maps = texthash:/etc/postfix/virtual, hash:/etc/aliases, pcre:/etc/postfix/maps/sender_login_maps.pcre'
      fi""",
     "      postconf 'smtpd_sender_login_maps = pcre:/etc/postfix/maps/sender_login_maps.pcre'"),
])

# Sign for the exact hosted domain. Authentication as a mailbox must not
# authorize signing for another tenant's domain, including a shared parent.
rewrite("/usr/local/bin/rspamd-dkim", [
    ("use_esld = true;\nallow_username_mismatch = true;",
     "use_esld = false;\nallow_username_mismatch = false;\nallow_hdrfrom_mismatch = false;"),
])
