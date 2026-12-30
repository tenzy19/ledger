package httpapi

import (
	"net/http"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
)

type depositRequest struct {
	ToAccount   string `json:"to_account"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	Description string `json:"description"`
}

type depositResponse struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	BookingDate   string    `json:"booking_date"`
}

type transferRequest struct {
	FromAccount string `json:"from_account"`
	ToAccount   string `json:"to_account"`
	Amount      int64  `json:"amount"`
	Currency    string `json:"currency"`
	Description string `json:"description"`
}

// transferResponse не содержит остатка получателя: отправителю его знать нельзя.
type transferResponse struct {
	TransactionID    uuid.UUID `json:"transaction_id"`
	BookingDate      string    `json:"booking_date"`
	FromBalanceAfter int64     `json:"from_balance_after"`
}

func (a *api) deposit(w http.ResponseWriter, r *http.Request) error {
	key, err := requestKey(r)
	if err != nil {
		return err
	}
	var req depositRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	to, err := accountID("to_account", req.ToAccount)
	if err != nil {
		return err
	}

	receipt, replayed, err := a.payments.Deposit(r.Context(), key, app.Deposit{
		To: to, Amount: req.Amount, Currency: req.Currency, Description: req.Description,
	})
	if err != nil {
		return err
	}
	a.logger.InfoContext(r.Context(), "deposit posted", "transaction_id", receipt.TransactionID, "replayed", replayed)

	writeJSON(w, http.StatusCreated, "application/json", depositResponse{
		TransactionID: receipt.TransactionID,
		BookingDate:   receipt.BookingDate.String(),
	})
	return nil
}

func (a *api) transfer(w http.ResponseWriter, r *http.Request) error {
	key, err := requestKey(r)
	if err != nil {
		return err
	}
	var req transferRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	from, err := accountID("from_account", req.FromAccount)
	if err != nil {
		return err
	}
	to, err := accountID("to_account", req.ToAccount)
	if err != nil {
		return err
	}

	receipt, replayed, err := a.payments.Transfer(r.Context(), key, app.Transfer{
		From: from, To: to, Amount: req.Amount, Currency: req.Currency, Description: req.Description,
	})
	if err != nil {
		return err
	}
	a.logger.InfoContext(r.Context(), "transfer posted", "transaction_id", receipt.TransactionID, "replayed", replayed)

	writeJSON(w, http.StatusCreated, "application/json", transferResponse{
		TransactionID:    receipt.TransactionID,
		BookingDate:      receipt.BookingDate.String(),
		FromBalanceAfter: receipt.FromBalanceAfter.Minor,
	})
	return nil
}

// accountID разбирает номер счёта из поля запроса.
func accountID(field, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.UUID{}, invalidRequest(field + " must be a UUID")
	}
	return id, nil
}
