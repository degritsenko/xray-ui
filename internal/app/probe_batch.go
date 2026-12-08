package app

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"time"
)

const batchProbeTimeout = 5 * time.Second

func (p *XrayProber) probeBatch(ctx context.Context, targets []probeTarget, report func(probeTarget, time.Duration, error)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	url, err := p.probeURL()
	if err != nil {
		return err
	}
	var listeners []net.Listener
	release := func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
		listeners = nil
	}
	defer release()
	var inbounds, outbounds, rules []any
	type job struct {
		target  probeTarget
		address string
	}
	var jobs []job
	ips := make(map[string]string)
	resolveErrors := make(map[string]error)
	for _, target := range targets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		host := target.node.Server
		ip, seen := ips[host]
		if !seen {
			ips[host], resolveErrors[host] = p.resolveProbeIP(ctx, target.node)
			ip = ips[host]
		}
		if err := resolveErrors[host]; err != nil {
			report(target, 0, err)
			continue
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return &probeFailure{message: "Could not reserve a port for server checks"}
		}
		listeners = append(listeners, listener)
		port := listener.Addr().(*net.TCPAddr).Port
		data, err := RenderProbeConfig(target.node, ip, p.Network.Interface(), port)
		if err != nil {
			report(target, 0, &probeFailure{message: "Invalid server configuration"})
			continue
		}
		var config struct{ Inbounds, Outbounds []map[string]any }
		if err := json.Unmarshal(data, &config); err != nil {
			return err
		}
		tag := strconv.Itoa(len(jobs))
		config.Inbounds[0]["tag"] = "in-" + tag
		config.Outbounds[0]["tag"] = "out-" + tag
		inbounds = append(inbounds, config.Inbounds[0])
		outbounds = append(outbounds, config.Outbounds[0])
		rules = append(rules, map[string]any{"type": "field", "inboundTag": []string{"in-" + tag}, "outboundTag": "out-" + tag})
		jobs = append(jobs, job{target, listener.Addr().String()})
	}
	if len(jobs) == 0 {
		return ctx.Err()
	}
	data, err := json.Marshal(map[string]any{
		"log":      map[string]any{"access": "none", "loglevel": xrayLogLevel("PROBE_LOG_LEVEL", "none")},
		"inbounds": inbounds, "outbounds": outbounds, "routing": map[string]any{"rules": rules},
	})
	if err != nil {
		return err
	}
	done, stop, err := p.startProbe(ctx, data, release)
	if err != nil {
		return err
	}
	defer stop()
	if err := waitProbe(ctx, done, jobs[0].address); err != nil {
		return err
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-done:
			return &probeFailure{message: "Check process exited"}
		default:
		}
		requestCtx, cancel := context.WithTimeout(ctx, batchProbeTimeout)
		delay, err := proxyDelay(requestCtx, job.address, url)
		cancel()
		report(job.target, delay, err)
	}
	return ctx.Err()
}
