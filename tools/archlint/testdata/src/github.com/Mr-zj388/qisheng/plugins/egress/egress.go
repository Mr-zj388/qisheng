package egress

import (
	h "net/http"

	_ "github.com/Mr-zj388/qisheng/sdk/gen/go/notes/v1" // want "框架层插件不得导入业务插件的契约"
)

type proxyTransport = h.Transport
type proxyClient = h.Client

var (
	_ = h.DefaultClient     // want "插件出网须使用 sdk/egress.NewClient"
	_ = h.DefaultTransport  // want "插件出网须使用 sdk/egress.NewClient"
	_ = h.Get               // want "插件出网须使用 sdk/egress.NewClient"
	_ = h.Head              // want "插件出网须使用 sdk/egress.NewClient"
	_ = h.Post              // want "插件出网须使用 sdk/egress.NewClient"
	_ = h.PostForm          // want "插件出网须使用 sdk/egress.NewClient"
	_ = &h.Transport{}      // want "插件出网须使用 sdk/egress.NewClient"
	_ = new(proxyTransport) // want "插件出网须使用 sdk/egress.NewClient"
	_ proxyTransport        // want "插件出网须使用 sdk/egress.NewClient"
)

func allowed(client *h.Client, transport *h.Transport) {
	_ = client.Get
	_ = transport
	_ = h.DefaultClient //egress:exempt 测试同一行豁免。

	//egress:exempt 测试上一行豁免。
	_ = h.Transport{}

	//egress:exempt
	_ = h.Get // want "插件出网须使用 sdk/egress.NewClient"

	//egress:exempt 中间隔一行不应豁免。

	_ = h.PostForm // want "插件出网须使用 sdk/egress.NewClient"
}

func clients(transport h.RoundTripper) {
	_ = h.Client{}                // want "插件出网须使用 sdk/egress.NewClient"
	_ = &h.Client{Timeout: 1}     // want "插件出网须使用 sdk/egress.NewClient"
	_ = &h.Client{Transport: nil} // want "插件出网须使用 sdk/egress.NewClient"
	var bare proxyClient          // want "插件出网须使用 sdk/egress.NewClient"
	_ = bare
	_ = new(proxyClient)                            // want "插件出网须使用 sdk/egress.NewClient"
	_ = &h.Client{Transport: (h.RoundTripper)(nil)} // want "插件出网须使用 sdk/egress.NewClient"
	_ = &h.Client{Transport: transport}
	_ = new(h.Client{Transport: transport})

	//egress:exempt 测试默认传输的豁免。
	_ = new(h.Client)

	_ = h.Client{Timeout: 1} //egress:exempt 测试行末豁免。
}
