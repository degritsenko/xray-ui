package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"
)

func (s *Server) checkTunnel(w http.ResponseWriter, r *http.Request, _ webSession) {
	if !s.manager.core.Running() {
		apiError(w, http.StatusConflict, "Xray is stopped")
		return
	}
	address, dnsOK, err := tunnelExternalIP(r.Context())
	if err != nil {
		apiError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ip": address, "dnsOK": dnsOK})
}

func tunnelExternalIP(parent context.Context) (string, bool, error) {
	dnsOK := false
	if runtime.GOOS != "linux" {
		return "", dnsOK, errors.New("tunnel diagnostics require Linux")
	}
	const host = "api.ipify.org"
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()

	dnsCtx, cancelDNS := context.WithTimeout(ctx, 4*time.Second)
	addresses, err := net.DefaultResolver.LookupIP(dnsCtx, "ip4", host)
	cancelDNS()
	dnsOK = err == nil && len(addresses) > 0
	endpoint := "https://" + host
	if !dnsOK {
		endpoint = "https://1.1.1.1/cdn-cgi/trace"
		addresses = []net.IP{net.IPv4(1, 1, 1, 1)}
	}

	dialer := net.Dialer{Control: bindDevice("tun0")}
	client := http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				for _, address := range addresses {
					conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(address.String(), "443"))
					if err == nil {
						return conn, nil
					}
				}
				return nil, errors.New("could not connect through tun0")
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", dnsOK, errors.New("could not prepare tunnel check")
	}
	response, err := client.Do(request)
	if err != nil {
		if !dnsOK {
			return "", dnsOK, errors.New("HTTPS request through tun0 failed; container DNS lookup also failed")
		}
		return "", dnsOK, errors.New("HTTPS request through tun0 failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", dnsOK, errors.New("test endpoint returned an unexpected HTTP status")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	value := strings.TrimSpace(string(body))
	if !dnsOK {
		value = ""
		for _, line := range strings.Split(string(body), "\n") {
			if ip, ok := strings.CutPrefix(line, "ip="); ok {
				value = strings.TrimSpace(ip)
				break
			}
		}
	}
	ip := net.ParseIP(value)
	if err != nil || ip == nil {
		return "", dnsOK, errors.New("test endpoint did not return an IP address")
	}
	return ip.String(), dnsOK, nil
}
