module github.com/skosovsky/routery/ext/redis

go 1.27.5

require (
	github.com/alicebob/miniredis/v2 v2.41.0
	github.com/redis/go-redis/v9 v9.24.1
	github.com/skosovsky/routery v0.0.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/yuin/gopher-lua v1.1.2 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/skosovsky/routery => ../..
