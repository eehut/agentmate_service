// Package version 保存 AgentMate 服务版本号。
//
// 可执行程序的版本号写在源码里，作为 go build 的默认值。
// 发布构建可以用链接器覆盖这个变量，而不必改代码：
//
//	go build -ldflags "-X agentmate/internal/version.Version=1.2.3"
//
// -X 只能改写字符串变量，所以 Version 不能声明成 const。
package version

// Version 是当前服务版本，使用语义化版本，不含前导 v。
var Version = "0.7.1"
