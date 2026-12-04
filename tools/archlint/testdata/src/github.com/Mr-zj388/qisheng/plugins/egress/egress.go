package egress

import (
	h "net/http"

	_ "github.com/Mr-zj388/qisheng/gen/go/notes/v1" // want "框架层插件不得导入业务插件的契约"
)

type proxyTransport = h.Transport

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
