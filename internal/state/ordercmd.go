package state

// Copied from emma-cli-v3 internal/cli/ordercmd.go (origin/main ec5c3bd):
// the paging of an order page (pgPage, pgSize, pgTotal), as one function
// that also gives the total pages. The commands and table views
// (progressView, changesView, changedFields) are left out: emma_order_get
// returns the SDK's objects as they are.

import emma "github.com/emma-community/emma-go-sdk-v3"

// OrderPaging is the paging of an order page: the server's numbers, else
// the request's page and size and the count shown. TotalPages is -1 when
// the server gave none.
func OrderPaging(pg *emma.OrderPage, pr emma.PageRequest) (page, size int, total int64, totalPages int) {
	page, size, total, totalPages = pr.Page, pr.Size, int64(len(pg.Content)), -1
	if pg.Page.Number != nil {
		page = int(*pg.Page.Number)
	}
	if pg.Page.Size != nil {
		size = int(*pg.Page.Size)
	}
	if pg.Page.TotalElements != nil {
		total = *pg.Page.TotalElements
	}
	if pg.Page.TotalPages != nil {
		totalPages = int(*pg.Page.TotalPages)
	}
	return page, size, total, totalPages
}
