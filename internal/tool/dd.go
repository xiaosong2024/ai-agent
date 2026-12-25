// 本文件提供学习和调试阶段使用的终端打印工具。
// DD 会尽量以缩进 JSON 展示变量；序列化失败时退回 Go 的 %#v 语法输出。
package tool

import (
	"encoding/json"
	"fmt"
	"reflect"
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
		fmt.Printf("=== dd #%d start===\n", i+1)
		dumpValue(v)
		fmt.Printf("=== dd #%d end===\n", i+1)
	}
}

// dumpValue 按类型打印单个值。
//
// 先显示 Go 类型，再根据类型选择打印方式：
// nil 打印 none；error 打印错误文本；结构体、map、切片、数组等优先使用缩进 JSON；
// 基础类型直接打印；无法 JSON 序列化时退回 %#v。
func dumpValue(v any) {
	if v == nil {
		fmt.Println("type: <nil>")
		fmt.Println("value: none")
		return
	}

	fmt.Printf("type: %s\n", reflect.TypeOf(v).String())

	if err, ok := v.(error); ok {
		fmt.Printf("value: %s\n", err.Error())
		return
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		bytes, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			fmt.Printf("value: %#v\n", v)
			return
		}
		fmt.Printf("value: %s\n", string(bytes))
	default:
		fmt.Printf("value: %#v\n", v)
	}
}
