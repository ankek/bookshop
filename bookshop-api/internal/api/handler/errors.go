package handler

import (
	"github.com/bookshop-app/bookshop/internal/api/httpx"
)

func errUnknownPermission(name string) error {
	return httpx.NewError(httpx.ErrValidationFailed, "Unknown permission: "+name)
}
