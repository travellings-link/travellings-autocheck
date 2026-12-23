package maintainer

// SetAPIBaseForTest 让其他包的测试把 GitHub API 指向 httptest 服务；返回恢复函数。
// 仅供测试使用，生产代码不应调用。
func SetAPIBaseForTest(u string) func() {
	old := apiBase
	apiBase = u
	return func() { apiBase = old }
}
