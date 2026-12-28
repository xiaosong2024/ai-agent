package utils

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// DD 调试打印，类似 PHP / Laravel 的 dd：把任意变量打到终端。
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

// PrintJSON 把任意值格式化成缩进 JSON 打到标准输出。
func PrintJSON(data any) {
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Printf("JSON 序列化失败：%v\n", err)
		return
	}
	fmt.Println(string(bytes))
}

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
