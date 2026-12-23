// package lab serves the lab catalog and, later, the lab pages
package lab

import (
	"context"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ursus161/shellcamp/internal/query"
)

const (
	defaultPageSize = 20
	maxPageSize     = 50
)

type Handler struct {
	q *query.Queries
}

func New(q *query.Queries) *Handler {
	return &Handler{q: q}
}

// Register puts the lab routes on g, which is the /api/v1 group
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/labs", h.list)
}

func (h *Handler) list(c *gin.Context) {
	size := defaultPageSize
	if s := c.Query("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxPageSize {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 50"})
			return
		}
		size = n
	}

	// no cursor = first page, start past every lab so it is the same query as the other pages
	at := pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	id := int64(math.MaxInt64)
	if s := c.Query("cursor"); s != "" {
		cur, err := decodeCursor(s)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "bad cursor"})
			return
		}
		at = pgtype.Timestamptz{Time: cur.at, Valid: true}
		id = cur.id
	}

	// ask for one extra row, if it comes back there is a next page
	labs, err := h.page(c.Request.Context(), c.Query("category"), strings.TrimSpace(c.Query("q")), at, id, int32(size+1))
	if err != nil {
		log.Printf("catalog: %v", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "could not load the catalog"})
		return
	}

	var next *string // stays nil on the last page, so the json has "next_cursor": null
	if len(labs) > size {
		labs = labs[:size]
		last := labs[size-1]
		s := cursor{at: last.PublishedAt.Time, id: last.ID}.encode()
		next = &s
	}
	if labs == nil {
		labs = []query.ListCatalogRow{} // [] instead of null in the json
	}
	c.JSON(http.StatusOK, gin.H{"labs": labs, "next_cursor": next})
}

// page picks one of the 4 catalog queries, they all return the same columns
// so every row converts to ListCatalogRow
func (h *Handler) page(ctx context.Context, category, search string, at pgtype.Timestamptz, id int64, limit int32) ([]query.ListCatalogRow, error) {
	if search != "" {
		search = escapeLike(search)
	}
	switch {
	case category == "" && search == "":
		return h.q.ListCatalog(ctx, query.ListCatalogParams{CursorAt: at, CursorID: id, PageSize: limit})

	case search == "":
		rows, err := h.q.ListCatalogByCategory(ctx, query.ListCatalogByCategoryParams{
			CategorySlug: category, CursorAt: at, CursorID: id, PageSize: limit,
		})
		out := make([]query.ListCatalogRow, len(rows))
		for i, r := range rows {
			out[i] = query.ListCatalogRow(r)
		}
		return out, err

	case category == "":
		rows, err := h.q.SearchCatalog(ctx, query.SearchCatalogParams{
			Search: search, CursorAt: at, CursorID: id, PageSize: limit,
		})
		out := make([]query.ListCatalogRow, len(rows))
		for i, r := range rows {
			out[i] = query.ListCatalogRow(r)
		}
		return out, err

	default:
		rows, err := h.q.SearchCatalogByCategory(ctx, query.SearchCatalogByCategoryParams{
			CategorySlug: category, Search: search, CursorAt: at, CursorID: id, PageSize: limit,
		})
		out := make([]query.ListCatalogRow, len(rows))
		for i, r := range rows {
			out[i] = query.ListCatalogRow(r)
		}
		return out, err
	}
}
