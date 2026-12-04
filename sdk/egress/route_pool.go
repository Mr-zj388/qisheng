package egress

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/internal/egresshttp"
)

// HTTP/2 会在 Transport.Proxy 之前查连接池，所以每个代理和直连各自持有传输。
type routePool struct {
	resolver     egressv1.EgressServiceClient
	newTransport func(*url.URL) *egresshttp.Transport
	idleTimeout  time.Duration
	mu           sync.Mutex
	routes       map[string]*pooledRoute
}

type pooledRoute struct {
	transport *egresshttp.Transport
	active    int
	idle      *time.Timer
}

func (p *routePool) RoundTrip(req *http.Request) (*http.Response, error) {
	key, err := p.resolve(req)
	var route *pooledRoute
	if err == nil {
		route, err = p.acquire(key)
	}
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}

	response, err := route.transport.RoundTrip(req)
	if err != nil || response.Body == http.NoBody {
		p.release(key, route)
		return response, err
	}
	finish := sync.OnceFunc(func() { p.release(key, route) })
	if body, ok := response.Body.(io.ReadWriteCloser); ok {
		response.Body = &upgradedBody{ReadWriteCloser: body, finish: finish}
	} else {
		response.Body = &routeBody{ReadCloser: response.Body, finish: finish}
	}
	return response, nil
}

func (p *routePool) acquire(key string) (*pooledRoute, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	route := p.routes[key]
	if route == nil {
		var proxy *url.URL
		if key != "" {
			var err error
			proxy, err = url.Parse(key)
			if err != nil {
				return nil, errors.New("出网服务返回的代理地址无法解析")
			}
		}
		route = &pooledRoute{transport: p.newTransport(proxy)}
		p.routes[key] = route
	}
	route.active++
	if route.idle != nil {
		route.idle.Stop()
		route.idle = nil
	}
	return route, nil
}

func (p *routePool) release(key string, route *pooledRoute) {
	p.mu.Lock()
	route.active--
	if route.active != 0 {
		p.mu.Unlock()
		return
	}
	if p.routes[key] != route {
		p.mu.Unlock()
		route.transport.CloseIdleConnections()
		return
	}
	// 例外列表可能让两条路由同时使用，只有没有进行中请求的路由才开始空闲回收。
	var timer *time.Timer
	timer = time.AfterFunc(p.idleTimeout, func() {
		p.mu.Lock()
		evict := p.routes[key] == route && route.idle == timer
		if evict {
			delete(p.routes, key)
		}
		p.mu.Unlock()
		if evict {
			route.transport.CloseIdleConnections()
		}
	})
	route.idle = timer
	p.mu.Unlock()
}

func (p *routePool) CloseIdleConnections() {
	p.mu.Lock()
	routes := p.routes
	p.routes = make(map[string]*pooledRoute)
	for _, route := range routes {
		if route.idle != nil {
			route.idle.Stop()
		}
	}
	p.mu.Unlock()
	for _, route := range routes {
		route.transport.CloseIdleConnections()
	}
}

type routeBody struct {
	io.ReadCloser
	finish func()
}

func (b *routeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.finish()
	}
	return n, err
}

func (b *routeBody) Close() error {
	defer b.finish()
	return b.ReadCloser.Close()
}

type upgradedBody struct {
	io.ReadWriteCloser
	finish func()
}

func (b *upgradedBody) Close() error {
	defer b.finish()
	return b.ReadWriteCloser.Close()
}
