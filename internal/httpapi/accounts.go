package httpapi

import (
	"encoding/json/v2"
	"net/http"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

const (
	maxBodyBytes = 64 << 10

	clientIDHeader = "X-Client-Id"
	keyHeader      = "Idempotency-Key"
)

type openAccountRequest struct {
	OwnerRef string `json:"owner_ref"`
	Currency string `json:"currency"`
}

type accountResponse struct {
	ID       uuid.UUID            `json:"id"`
	IBAN     domain.IBAN          `json:"iban"`
	OwnerRef string               `json:"owner_ref"`
	Currency domain.Currency      `json:"currency"`
	Status   domain.AccountStatus `json:"status"`
	// Суммы в тиынах и центах.
	Balance   int64     `json:"balance"`
	Held      int64     `json:"held"`
	Available int64     `json:"available"`
	CreatedAt time.Time `json:"created_at"`
}

func (a *api) openAccount(w http.ResponseWriter, r *http.Request) error {
	key, err := requestKey(r)
	if err != nil {
		return err
	}
	var req openAccountRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}

	account, replayed, err := a.accounts.Open(r.Context(), key, req.OwnerRef, req.Currency)
	if err != nil {
		return err
	}
	a.logger.InfoContext(r.Context(), "account opened",
		"account_id", account.ID, "iban", account.IBAN.Masked(), "replayed", replayed)

	w.Header().Set("Location", "/v1/accounts/"+account.ID.String())
	return writeAccount(w, http.StatusCreated, account)
}

func (a *api) getAccount(w http.ResponseWriter, r *http.Request) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return invalidRequest("account id must be a UUID")
	}
	account, err := a.accounts.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return writeAccount(w, http.StatusOK, account)
}

func writeAccount(w http.ResponseWriter, status int, account domain.Account) error {
	available, err := account.Available()
	if err != nil {
		return err
	}
	writeJSON(w, status, "application/json", accountResponse{
		ID:        account.ID,
		IBAN:      account.IBAN,
		OwnerRef:  account.OwnerRef,
		Currency:  account.Currency(),
		Status:    account.Status,
		Balance:   account.Balance.Minor,
		Held:      account.Held.Minor,
		Available: available.Minor,
		CreatedAt: account.CreatedAt,
	})
	return nil
}

// requestKey узнаёт, кто прислал изменяющий запрос и под каким ключом. Имя клиента
// здесь не защита: в настоящем банке был бы mTLS или токен.
func requestKey(r *http.Request) (app.RequestKey, error) {
	for _, name := range []string{clientIDHeader, keyHeader} {
		if len(r.Header.Values(name)) > 1 {
			return app.RequestKey{}, invalidRequest(name + " header must appear once")
		}
	}
	return app.NewRequestKey(r.Header.Get(clientIDHeader), r.Header.Get(keyHeader))
}

// decode читает из тела ровно один объект и не прощает неоднозначности: опечатка
// в имени поля или вторая сумма в денежном API не должны пройти молча.
//
// Прежний encoding/json не подходит: из повторённых полей он берёт последнее, не
// различает регистр в именах и заменяет битый UTF-8. Вторая версия всё это отклоняет.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	body := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.UnmarshalRead(body, v, json.RejectUnknownMembers(true)); err != nil {
		return invalidRequest("body must be a single JSON object with known, unique fields, at most 64 KB")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, contentType string, v any) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// Ошибка записи означает, что клиент уже ушёл. Делать с ней нечего.
	_ = json.MarshalWrite(w, v)
}
