package cpanel

import "slices"

type TLSCandidate struct {
	Hostname string
	Files    map[string]string
}

// TLSCandidates matches hostname-named PEM files for included sites.
func (p Plan) TLSCandidates() []TLSCandidate {
	var result []TLSCandidate
	if !p.RestoreTLS {
		return nil
	}
	for _, domain := range p.Domains {
		host := domain.Name
		if hostname(host) != host || domain.Docroot == "" || blockedWebRoot(domain.Docroot) {
			continue
		}
		cert, key := "sslcerts/"+host+".crt", "sslkeys/"+host+".key"
		combined := "apache_tls/" + host + "/combined"
		dest := "tls/" + host + "/"
		var files map[string]string
		if slices.Contains(p.Certificates, cert) && slices.Contains(p.Certificates, key) {
			files = map[string]string{cert: dest + "cert.pem", key: dest + "key.pem"}
			bundle := "sslcerts/" + host + ".cabundle"
			if slices.Contains(p.Certificates, bundle) {
				files[bundle] = dest + "chain.pem"
			}
		} else if slices.Contains(p.Certificates, combined) {
			files = map[string]string{combined: dest + "combined.pem"}
		}
		if len(files) > 0 {
			result = append(result, TLSCandidate{Hostname: host, Files: files})
		}
	}
	return result
}
