module github.com/Sevyn17/tenon

go 1.26.0

// v0.1.0 的文档文件名含全角标点，Go 模块 zip 不接受，go get 下载不了。
retract v0.1.0

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/google/uuid v1.6.0
	golang.org/x/net v0.64.0
	golang.org/x/sys v0.50.0
	golang.org/x/text v0.44.0
)
