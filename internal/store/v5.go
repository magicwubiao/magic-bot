package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// migrationsV5 adds payment provider metadata and invoices.
var migrationsV5 = []string{
	`ALTER TABLE billing_orders ADD COLUMN provider TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE billing_orders ADD COLUMN provider_ref TEXT NOT NULL DEFAULT ''`,
	`CREATE TABLE billing_invoices (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		number TEXT NOT NULL UNIQUE,
		order_id INTEGER NOT NULL UNIQUE,
		user_id INTEGER NOT NULL,
		plan TEXT NOT NULL,
		amount_cents INTEGER NOT NULL,
		currency TEXT NOT NULL DEFAULT 'usd',
		provider TEXT NOT NULL DEFAULT '',
		provider_ref TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'paid',
		created_at TEXT NOT NULL,
		refunded_at TEXT
	)`,
	`CREATE INDEX idx_billing_invoices_user ON billing_invoices(user_id, id DESC)`,
}

// BillingInvoice is an issued invoice for a paid order.
type BillingInvoice struct {
	ID          int64      `json:"id"`
	Number      string     `json:"number"`
	OrderID     int64      `json:"order_id"`
	UserID      int64      `json:"user_id"`
	Plan        string     `json:"plan"`
	AmountCents int64      `json:"amount_cents"`
	Currency    string     `json:"currency"`
	Provider    string     `json:"provider"`
	ProviderRef string     `json:"provider_ref"`
	Status      string     `json:"status"` // paid, refunded
	CreatedAt   time.Time  `json:"created_at"`
	RefundedAt  *time.Time `json:"refunded_at,omitempty"`
}

// CreateInvoice inserts an invoice for order o unless one already exists
// (idempotent for payment webhook retries). On return inv holds the stored row.
func (d *DB) CreateInvoice(ctx context.Context, inv *BillingInvoice) error {
	now := d.now().UTC()
	if inv.Currency == "" {
		inv.Currency = "usd"
	}
	if inv.Status == "" {
		inv.Status = "paid"
	}
	if inv.Number == "" {
		inv.Number = fmt.Sprintf("INV-%s-%06d", now.Format("20060102"), inv.OrderID)
	}
	_, err := d.ExecContext(ctx,
		`INSERT INTO billing_invoices (number, order_id, user_id, plan, amount_cents, currency, provider, provider_ref, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(order_id) DO NOTHING`,
		inv.Number, inv.OrderID, inv.UserID, inv.Plan, inv.AmountCents, inv.Currency, inv.Provider, inv.ProviderRef, inv.Status, formatTime(now))
	if err != nil {
		return err
	}
	stored, err := d.InvoiceByOrderID(ctx, inv.OrderID)
	if err != nil {
		return err
	}
	*inv = *stored
	return nil
}

// InvoiceByOrderID loads the invoice issued for an order.
func (d *DB) InvoiceByOrderID(ctx context.Context, orderID int64) (*BillingInvoice, error) {
	row := d.QueryRowContext(ctx,
		`SELECT id, number, order_id, user_id, plan, amount_cents, currency, provider, provider_ref, status, created_at, refunded_at
		 FROM billing_invoices WHERE order_id = ?`, orderID)
	return scanInvoice(row)
}

// InvoiceByID loads an invoice by its id.
func (d *DB) InvoiceByID(ctx context.Context, id int64) (*BillingInvoice, error) {
	row := d.QueryRowContext(ctx,
		`SELECT id, number, order_id, user_id, plan, amount_cents, currency, provider, provider_ref, status, created_at, refunded_at
		 FROM billing_invoices WHERE id = ?`, id)
	return scanInvoice(row)
}

type invoiceScanner interface {
	Scan(dest ...any) error
}

func scanInvoice(row invoiceScanner) (*BillingInvoice, error) {
	var inv BillingInvoice
	var created string
	var refunded sql.NullString
	err := row.Scan(&inv.ID, &inv.Number, &inv.OrderID, &inv.UserID, &inv.Plan, &inv.AmountCents,
		&inv.Currency, &inv.Provider, &inv.ProviderRef, &inv.Status, &created, &refunded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inv.CreatedAt = parseTime(created)
	if refunded.Valid && refunded.String != "" {
		t := parseTime(refunded.String)
		inv.RefundedAt = &t
	}
	return &inv, nil
}

// ListInvoices returns invoices newest first; userID 0 lists all users.
func (d *DB) ListInvoices(ctx context.Context, userID int64, limit int) ([]BillingInvoice, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, number, order_id, user_id, plan, amount_cents, currency, provider, provider_ref, status, created_at, refunded_at FROM billing_invoices`
	var args []any
	if userID > 0 {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BillingInvoice{}
	for rows.Next() {
		var inv BillingInvoice
		var created string
		var refunded sql.NullString
		if err := rows.Scan(&inv.ID, &inv.Number, &inv.OrderID, &inv.UserID, &inv.Plan, &inv.AmountCents,
			&inv.Currency, &inv.Provider, &inv.ProviderRef, &inv.Status, &created, &refunded); err != nil {
			return nil, err
		}
		inv.CreatedAt = parseTime(created)
		if refunded.Valid && refunded.String != "" {
			t := parseTime(refunded.String)
			inv.RefundedAt = &t
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// MarkInvoiceRefunded transitions a paid invoice to refunded.
func (d *DB) MarkInvoiceRefunded(ctx context.Context, id int64) error {
	now := formatTime(d.now().UTC())
	res, err := d.ExecContext(ctx, `UPDATE billing_invoices SET status = 'refunded', refunded_at = ? WHERE id = ? AND status = 'paid'`, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// MarkBillingOrderRefunded transitions a paid order to refunded.
func (d *DB) MarkBillingOrderRefunded(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `UPDATE billing_orders SET status = 'refunded' WHERE id = ? AND status = 'paid'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

// SetBillingOrderPaymentRef records the payment provider reference on an order.
func (d *DB) SetBillingOrderPaymentRef(ctx context.Context, id int64, provider, ref string) error {
	_, err := d.ExecContext(ctx, `UPDATE billing_orders SET provider = ?, provider_ref = ? WHERE id = ?`, provider, ref, id)
	return err
}
