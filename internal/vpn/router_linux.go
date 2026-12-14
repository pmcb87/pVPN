//go:build linux

package vpn

func newRouter(onLog func(string)) Router {
	rm := NewRouteManager()
	rm.SetOnLog(onLog)
	return rm
}
