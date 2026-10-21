package kube

import (
	"context"
	"errors"
	"io"
	"net/http"

	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"
)

// PortForward forwards local ports to a pod until ctx ends or the
// connection fails. ports are "local:remote" pairs; local 0 picks a free
// port. ready receives the bound ports once every listener is up. It uses
// WebSockets, falling back to SPDY for older API servers.
func (c *Clients) PortForward(ctx context.Context, namespace, pod string, ports []string, ready func([]portforward.ForwardedPort)) error {
	url := c.Kube.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(c.Config)
	if err != nil {
		return err
	}
	dialer := spdy.NewDialerForStreaming(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	if tunnel, err := portforward.NewSPDYOverWebsocketDialerForStreaming(url, c.Config); err == nil {
		dialer = portforward.NewFallbackDialerForStreaming(tunnel, dialer, func(err error) bool {
			return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
		})
	}
	readyCh := make(chan struct{})
	fw, err := portforward.NewOnAddressesForStreamingWithContext(ctx, dialer, []string{"127.0.0.1"}, ports, readyCh, io.Discard, io.Discard)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- fw.ForwardPorts() }()
	select {
	case <-readyCh:
		if ready != nil {
			bound, err := fw.GetPorts()
			if err != nil {
				return err
			}
			ready(bound)
		}
	case err := <-errCh:
		return Classify(err)
	case <-ctx.Done():
		return ctx.Err()
	}
	err = <-errCh
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return Classify(err)
}
