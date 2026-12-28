package persistence

import "testing"

// TestInjectedStores 不加载 profile，SQLite 单独注入不能让依赖 Redis 的路径假报就绪。
func TestInjectedStores(t *testing.T) {
	g := UseMemoryDBForTest(t)
	if Init() == nil {
		t.Fatal("缺少 Redis")
	}
	UseRedisForTest(t)
	if err := Init(); err != nil || db != g {
		t.Fatal("未使用测试依赖", err)
	}
	if err := CheckCatalogAccess(); err != nil {
		t.Fatal(err)
	}
	if err := g.Migrator().DropTable("cfg_item"); err != nil {
		t.Fatal(err)
	}
	if CheckCatalogAccess() == nil {
		t.Fatal("目录不可读仍通过")
	}
}
