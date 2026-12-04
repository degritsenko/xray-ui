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
	address, err := tunnelExternalIP(r.Context())
	if err != nil {
		apiError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ip": address})
}

func tunnelExternalIP(parent context.Context) (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("tunnel diagnostics require Linux")
	}
	const host = "api.ipify.org"
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()

	dnsCtx, cancelDNS := context.WithTimeout(ctx, 4*time.Second)
	addresses, err := net.DefaultResolver.LookupIP(dnsCtx, "ip4", host)
	cancelDNS()
	if err != nil || len(addresses) == 0 {
		return "", errors.New("DNS lookup for the test endpoint failed")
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host, nil)
	if err != nil {
		return "", errors.New("could not prepare tunnel check")
	}
	response, err := client.Do(request)
	if err != nil {
		return "", errors.New("HTTPS request through tun0 failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("test endpoint returned an unexpected HTTP status")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64))
	ip := net.ParseIP(strings.TrimSpace(string(body)))
	if err != nil || ip == nil {
		return "", errors.New("test endpoint did not return an IP address")
	}
	return ip.String(), nil
}
