package utils

import (
	// encoding/json 把结构体转成可读的 JSON 输出。
	"encoding/json"
	// fmt 往终端打印调试信息。
	"fmt"
	// reflect 判断变量种类，决定用 JSON 还是 %#v 打印。
	"reflect"
)

// DD 调试打印，类似 PHP / Laravel 的 dd：把任意变量打到终端。
// 只用于本地排查，不要留在业务主流程里：它直接写标准输出，会污染日志。
func DD(values ...any) {
	// 不传参数时给一个明确提示，避免看起来“什么都没发生”。
	if len(values) == 0 {
		fmt.Println("dd: <empty>")
		return
	}
	// 支持一次打印多个值，用编号把每段隔开，输出里不会串在一起。
	for i, v := range values {
		fmt.Printf("=== dd #%d start===\n", i+1)
		dumpValue(v)
		fmt.Printf("=== dd #%d end===\n", i+1)
	}
}

// PrintJSON 把任意值格式化成缩进 JSON 打到标准输出。
// 缩进版方便肉眼核对嵌套结构，比如一条完整的聊天请求体。
func PrintJSON(data any) {
	// 序列化失败不 panic：调试工具本身不该把程序搞崩。
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Printf("JSON 序列化失败：%v\n", err)
		return
	}
	fmt.Println(string(bytes))
}

// dumpValue 打印单个值的类型和内容。
// 对结构体、map、切片走 JSON，对基础类型走 %#v，兼顾可读性和完整性。
func dumpValue(v any) {
	// nil 单独处理：reflect.TypeOf(nil) 会返回 nil，后面直接 .String() 会 panic。
	if v == nil {
		fmt.Println("type: <nil>")
		fmt.Println("value: none")
		return
	}
	fmt.Printf("type: %s\n", reflect.TypeOf(v).String())
	// 错误对象打 Error() 更可读，也避免 JSON 序列化把未导出字段丢掉后看起来像空对象。
	if err, ok := v.(error); ok {
		fmt.Printf("value: %s\n", err.Error())
		return
	}
	// 按 Kind 分流：复合类型转 JSON，基础类型直接格式化。
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		bytes, err := json.MarshalIndent(v, "", "  ")
		// 有些类型（含 channel、func 字段）无法序列化，退回 %#v 保证至少能看到结构。
		if err != nil {
			fmt.Printf("value: %#v\n", v)
			return
		}
		fmt.Printf("value: %s\n", string(bytes))
	default:
		// %#v 会带上类型信息，看数字、字符串、布尔时更明确。
		fmt.Printf("value: %#v\n", v)
	}
}
