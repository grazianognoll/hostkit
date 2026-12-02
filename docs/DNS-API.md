# Customer DNS records

Use a customer API key with `dns:write` scope for all requests in this guide. Register the exact zone hostname on a site owned by the key’s tenant and complete its TXT ownership challenge. HostKit checks the claim on every request. Access ends when the claim becomes inactive or the DNS verifier detects missing proof.

| Method | Path relative to `/api/v1` | Operation |
| --- | --- | --- |
| GET | `/dns/zones/{domain}/records` | List editable records or saved manual instructions |
| POST | `/dns/zones/{domain}/records` | Add a record |
| PATCH | `/dns/zones/{domain}/records/{record}` | Replace a record by its returned ID |
| DELETE | `/dns/zones/{domain}/records/{record}?confirm=true` | Remove a record by its returned ID |

POST and PATCH take the entire record. Use an absolute zone-local name or `@` for the apex. TTL is 60–86,400 seconds. TXT accepts a single string of up to 255 bytes. CNAME and MX take hostnames, and MX optionally takes a numeric `priority`. SRV content uses `priority weight port target`. CAA content uses the presentation format `0 issue "ca.example.net"`.

```json
{"type":"A","name":"app.example.com","content":"192.0.2.10","ttl":300}
```

A, AAAA, CNAME, TXT, MX, SRV and CAA are editable. The API reserves the HostKit ownership challenge namespace and HostKit mail records, including SPF, DKIM, DMARC, MTA-STS, TLS reporting, autoconfig, autodiscover, and MX for a hostname registered with HostKit mail. Use the mail DNS endpoint for managed mail records.

## Provider setup

A verified zone with no mail-domain entry defaults to manual. Use the mail domain's DNS provider settings to select Cloudflare and supply a token for the exact zone. Grant Zone Read and DNS Edit permissions for that zone. HostKit encrypts the token with `HOSTKIT_SECRET_KEY`. The agent does not need the token. The API uses the fixed Cloudflare endpoint and matches the exact zone before editing records. [Cloudflare DNS records API](https://developers.cloudflare.com/api/resources/dns/subresources/records/)

Manual zones return `manual: true`. The list returns up to 500 saved desired records for that claim. Use `data.instruction` to publish, replace, or remove the record at the authoritative provider. On replacement, `data.previous` identifies the record to replace. Manual listings contain HostKit’s saved instructions, and changes take effect after publication at the provider. The product exposes these zone operations through the API.
