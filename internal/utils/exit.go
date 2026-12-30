package utils

import "os"

// Die 立即以状态码 1 退出进程，仅用于本地调试或致命错误演示。
// 业务层不要直接调用；应返回 error，由入口统一处理退出码。
//
// 注意 os.Exit 不会执行 defer，也不会刷新缓冲区，调用前要把该落的日志落完。
func Die() {
	os.Exit(1)
}
