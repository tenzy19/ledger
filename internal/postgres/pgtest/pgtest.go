// Package pgtest поднимает для тестов настоящий PostgreSQL в Docker. Заглушка
// вместо базы не проверила бы ограничения и запросы, ради которых тесты и нужны.
package pgtest

import (
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Start запускает отдельный контейнер и возвращает адрес пустой базы.
// Контейнер удаляется после теста. С флагом -short такие тесты пропускаются.
func Start(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}

	ctx := t.Context()
	container, err := tcpostgres.Run(ctx, "postgres:18",
		tcpostgres.WithDatabase("ledger"),
		tcpostgres.WithUsername("ledger"),
		tcpostgres.WithPassword("ledger"),
		tcpostgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}

	url, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres address: %v", err)
	}
	return url
}
