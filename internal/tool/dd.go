// 本文件提供学习和调试阶段使用的终端打印工具。
// DD 会尽量以缩进 JSON 展示变量；序列化失败时退回 Go 的 %#v 语法输出。
package tool

import (
	"encoding/json"
	"fmt"
)

// DD 调试打印，类似 PHP / Laravel 的 dd：把任意变量打到终端。
// 结构体、切片、map 会以缩进 JSON 展示；JSON 序列化失败时退回 Go 语法（%#v）。
// Go 里导出函数必须大写，所以包外调用写成 tool.DD(...)，不是 tool.dd(...)。
//
// 用法：
//
//	tool.DD(order)
//	tool.DD(orderID, req, result)
func DD(values ...any) {
	if len(values) == 0 {
		fmt.Println("dd: <empty>")
		return
	}

	for i, v := range values {
		if len(values) > 1 {
			fmt.Printf("=== dd #%d ===\n", i+1)
		}
		dumpValue(v)
	}
}

// dumpValue 打印单个值。
//
// nil 直接输出 null；其他值优先使用缩进 JSON，方便阅读结构体、切片和 map。
// 如果值包含无法 JSON 序列化的内容，则使用 %#v 输出 Go 语法表示，保证调试信息不丢失。
func dumpValue(v any) {
	if v == nil {
		fmt.Println("null")
		return
	}

	bytes, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Printf("%#v\n", v)
		return
	}
	fmt.Println(string(bytes))
}
