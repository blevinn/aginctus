package gateway

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var errGatewayRelay = errors.New("protected gateway relay configuration or scope unverified")

func relayAddress(ip string) (netip.Addr, error) {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is4() || !a.IsPrivate() || a.String() != ip {
		return netip.Addr{}, errGatewayRelay
	}
	return a, nil
}

// Only the client-facing API crosses the two independent bridges. This
// is not an administrative API, provider proxy or arbitrary CONNECT tunnel.
func relayRoute(r *http.Request) bool {
	if r.URL.IsAbs() || r.URL.Host != "" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.Header.Get("Upgrade") != "" || len(r.Header.Values("Authorization")) != 1 {
		return false
	}
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" || len(key) > 4096 || strings.ContainsAny(key, " \r\n\t") {
		return false
	}
	switch r.URL.Path {
	case "/v1/models":
		return r.Method == http.MethodGet && r.ContentLength == 0
	case "/v1/responses", "/v1/chat/completions":
		return r.Method == http.MethodPost && r.ContentLength <= 32<<20
	default:
		return false
	}
}

func newGatewayRelay(upstream netip.Addr) http.Handler {
	target := &url.URL{Scheme:"http",Host:net.JoinHostPort(upstream.String(),"4000")}
	transport := &http.Transport{
		Proxy:nil, DialContext:(&net.Dialer{Timeout:5*time.Second}).DialContext,
		DisableCompression:true, MaxIdleConns:16, MaxConnsPerHost:16,
		ResponseHeaderTimeout:2*time.Minute, IdleConnTimeout:30*time.Second,
	}
	proxy := &httputil.ReverseProxy{
		Transport:transport, ErrorLog:log.New(io.Discard,"",0), FlushInterval:-1,
		Rewrite:func(p *httputil.ProxyRequest){
			p.SetURL(target)
			// Forward the narrow application protocol only. Do not trust
			// client-controlled forwarding or LiteLLM admin/trace headers.
			p.Out.Header=make(http.Header)
			for _, name:=range []string{"Authorization","Accept","Content-Type","User-Agent","X-Opencode-Session","X-Opencode-Session-Id"}{
				for _,v:=range p.In.Header.Values(name){p.Out.Header.Add(name,v)}
			}
		},
		ModifyResponse:func(resp *http.Response)error{
			if resp.StatusCode>=300 && resp.StatusCode<400 {return errGatewayRelay}
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler:func(w http.ResponseWriter,_ *http.Request,_ error){http.Error(w,"gateway unavailable",http.StatusBadGateway)},
	}
	return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
		if !relayRoute(r){http.Error(w,"gateway request denied",http.StatusForbidden);return}
		r.Body=http.MaxBytesReader(w,r.Body,32<<20)
		proxy.ServeHTTP(w,r)
	})
}

// ServeLocalGatewayRelay uses only a systemd-owned, interface-bound TCP
// listener. No Incus socket, API credentials, file handoff or privilege is
// available to the relay. The independent administrator must preflight the
// exact listener/target, exclude unrelated bridge writers, and stop the
// socket and service before changing either attachment or gateway revision.
func ServeLocalGatewayRelay(ctx context.Context, bridge, listenIP, upstreamIP string) error {
	local,err:=relayAddress(listenIP)
	if err!=nil{return err}
	upstream,err:=relayAddress(upstreamIP)
	if err!=nil || local==upstream || os.Geteuid()==0 || !nativeDeviceName.MatchString(bridge) ||
		os.Getenv("LISTEN_PID")!=strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS")!="1" {
		return errGatewayRelay
	}
	f:=os.NewFile(3,"gateway relay listener")
	if f==nil{return errGatewayRelay}
	listener,err:=net.FileListener(f)
	_ = f.Close()
	if err!=nil{return errGatewayRelay}
	defer listener.Close()
	tcp,ok:=listener.(*net.TCPListener)
	if !ok||tcp.Addr().String()!=net.JoinHostPort(local.String(),"4000"){return errGatewayRelay}
	raw,err:=tcp.SyscallConn()
	if err!=nil{return errGatewayRelay}
	var device string
	var sockErr error
	if err:=raw.Control(func(fd uintptr){device,sockErr=unix.GetsockoptString(int(fd),unix.SOL_SOCKET,unix.SO_BINDTODEVICE)});err!=nil||sockErr!=nil||device!=bridge{
		return errGatewayRelay
	}
	server:=&http.Server{Handler:newGatewayRelay(upstream),ReadHeaderTimeout:5*time.Second,ReadTimeout:2*time.Minute,
		WriteTimeout:10*time.Minute,IdleTimeout:30*time.Second,MaxHeaderBytes:16<<10,ErrorLog:log.New(io.Discard,"",0),
		BaseContext:func(net.Listener)context.Context{return ctx}}
	stop:=context.AfterFunc(ctx,func(){_ = server.Close()})
	defer stop()
	err=server.Serve(listener)
	if errors.Is(err,http.ErrServerClosed)&&ctx.Err()!=nil{return nil}
	return errGatewayRelay
}
