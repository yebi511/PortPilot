package filesystem

import (
	"errors"
	"strings"
)

// ValidateName accepts one directory entry name. Paths and traversal are
// reserved for navigation, never for file creation or rename commands.
func ValidateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return errors.New("请输入有效的文件或目录名称")
	}
	return nil
}
