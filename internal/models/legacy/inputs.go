// Package legacy groups retained unused input shapes and wallet entities for backward compatibility.
package legacy

import "livesteam_app/internal/models"

type Wallet = models.Wallet
type Transaction = models.Transaction

var RegisterInput struct {
	Username string `json:"username" binding:"required"`
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}
