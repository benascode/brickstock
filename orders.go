package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Suppliers. Both deliver to Switzerland, at BrickLink it depends on the shop.
const (
	supplierLEGO      = "lego"
	supplierBrickLink = "bricklink"
)

var suppliers = []option{{supplierLEGO, "LEGO Pick a Brick"}, {supplierBrickLink, "BrickLink"}}

const (
	legoListSize   = 200 // different parts in one upload to Pick a Brick
	maxUnavailable = 1 << 20
)

// need is a number of pieces that a physical set still lacks and that nobody
// has ordered yet.
type need struct {
	SetID, PartID int64
	SetName       string
	Position      Position // without Quantity, Element and Sets
	Quantity      int
	Unavailable   bool // LEGO does not sell it
}

// Position is a part in one color, added up over several sets.
type Position struct {
	PartNum, ColorID         string
	Name, Color, RGB, ImgURL string
	Element                  string // number of the part in this color at LEGO
	List                     int    // number of the file for LEGO
	Quantity                 int
	Received                 bool
	Sets                     []string
}

// Key identifies the position in forms.
func (p Position) Key() string { return p.PartNum + ":" + p.ColorID }

// PictureURL returns the address of the local picture.
func (p Position) PictureURL() string { return "/pictures/" + pictureKey(p.ImgURL) }

// CatalogURL is the page with the numbers that other shops use for the part.
func (p Position) CatalogURL() string {
	return "https://rebrickable.com/parts/" + url.PathEscape(p.PartNum) + "/"
}

var plainPartNum = regexp.MustCompile(`^[0-9]+$`)

// OnBrickLink reports whether the numbers of BrickLink are known. The numbers
// of variants (3069b), printed and assembled parts differ between the
// catalogs, and one unknown number makes BrickLink refuse the whole list.
func (p Position) OnBrickLink() bool {
	return plainPartNum.MatchString(p.PartNum) && brickLinkColors[p.Color] != 0
}

// addUp joins the same part of several sets.
func addUp(list []Position, p Position, setName string) []Position {
	i := slices.IndexFunc(list, func(o Position) bool { return o.Key() == p.Key() && o.Received == p.Received })
	if i < 0 {
		list = append(list, p)
		i = len(list) - 1
		list[i].Quantity = 0
	}
	list[i].Quantity += p.Quantity
	if !slices.Contains(list[i].Sets, setName) {
		list[i].Sets = append(list[i].Sets, setName)
	}
	return list
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func needs(ctx context.Context, q querier) ([]need, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id, p.id, s.name, p.part_num, p.color_id, p.name, p.color, p.rgb, p.img_url,
		p.quantity - c.found - (SELECT coalesce(sum(i.quantity), 0) FROM order_items i
			WHERE i.set_id = s.id AND i.part_id = p.id AND NOT i.received) AS open,
		EXISTS (SELECT 1 FROM unavailable_parts u WHERE u.part_num = p.part_num AND u.color_id = p.color_id)
		FROM part_counts c JOIN sets s ON s.id = c.set_id JOIN set_parts p ON p.id = c.part_id
		WHERE c.found < p.quantity AND open > 0 ORDER BY p.color, p.name, p.part_num, s.id`)
	return collect(rows, err, func(r *sql.Rows, n *need) error {
		p := &n.Position
		return r.Scan(&n.SetID, &n.PartID, &n.SetName, &p.PartNum, &p.ColorID, &p.Name, &p.Color, &p.RGB, &p.ImgURL,
			&n.Quantity, &n.Unavailable)
	})
}

// Order is a purchase at a supplier.
type Order struct {
	ID        int64
	Supplier  string
	CreatedAt time.Time
	Pieces    int
	Open      int // pieces that have not arrived
}

// URL returns the address of the page of the order.
func (o Order) URL() string { return "/orders/" + strconv.FormatInt(o.ID, 10) }

const selectOrders = `SELECT o.id, o.supplier, o.created_at, coalesce(sum(i.quantity), 0),
	coalesce(sum(iif(i.received, 0, i.quantity)), 0)
	FROM orders o LEFT JOIN order_items i ON i.order_id = o.id `

func scanOrder(r *sql.Rows, o *Order) error {
	var created int64
	err := r.Scan(&o.ID, &o.Supplier, &created, &o.Pieces, &o.Open)
	o.CreatedAt = time.Unix(created, 0)
	return err
}

// Orders lists all orders, the newest first.
func (s *Store) Orders(ctx context.Context) ([]Order, error) {
	rows, err := s.db.QueryContext(ctx, selectOrders+"GROUP BY o.id ORDER BY o.id DESC")
	return collect(rows, err, scanOrder)
}

// Order returns one order with its positions.
func (s *Store) Order(ctx context.Context, id int64) (Order, []Position, error) {
	rows, err := s.db.QueryContext(ctx, selectOrders+"WHERE o.id = ? GROUP BY o.id", id)
	orders, err := collect(rows, err, scanOrder)
	if err != nil {
		return Order{}, nil, err
	}
	if len(orders) == 0 {
		return Order{}, nil, errNotFound
	}
	type item struct {
		Position
		set string
	}
	rows, err = s.db.QueryContext(ctx, `SELECT p.part_num, p.color_id, p.name, p.color, p.rgb, p.img_url,
		i.element_id, i.list, i.quantity, i.received, s.name
		FROM order_items i JOIN set_parts p ON p.id = i.part_id JOIN sets s ON s.id = i.set_id
		WHERE i.order_id = ? ORDER BY i.received, p.color, p.name, p.part_num, s.id`, id)
	items, err := collect(rows, err, func(r *sql.Rows, i *item) error {
		return r.Scan(&i.PartNum, &i.ColorID, &i.Name, &i.Color, &i.RGB, &i.ImgURL, &i.Element, &i.List, &i.Quantity, &i.Received, &i.set)
	})
	var positions []Position
	for _, i := range items {
		positions = addUp(positions, i.Position, i.set)
	}
	return orders[0], positions, err
}

// AddOrder orders what the sets need and the supplier has. It returns
// errNotFound if there is nothing to order.
func (s *Store) AddOrder(ctx context.Context, supplier string, setIDs []int64, elements map[string]string) (o Order, err error) {
	o.Supplier = supplier
	err = s.tx(ctx, func(tx *sql.Tx) error {
		list, err := needs(ctx, tx)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO orders (supplier, created_at) VALUES (?, ?)", supplier, time.Now().Unix())
		if err != nil {
			return err
		}
		if o.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		lists := map[string]int{} // the same part of all sets goes into one list
		for _, n := range list {
			if !slices.Contains(setIDs, n.SetID) || n.supplier(elements) != supplier {
				continue
			}
			key := n.Position.Key()
			if lists[key] == 0 {
				lists[key] = len(lists)/legoListSize + 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_items (order_id, set_id, part_id, element_id, list, quantity)
				VALUES (?, ?, ?, ?, ?, ?)`, o.ID, n.SetID, n.PartID, elements[key], lists[key], n.Quantity); err != nil {
				return err
			}
		}
		if len(lists) == 0 {
			return errNotFound
		}
		return nil
	})
	return o, err
}

func (n need) supplier(elements map[string]string) string {
	if n.Unavailable || elements[n.Position.Key()] == "" {
		return supplierBrickLink
	}
	return supplierLEGO
}

const itemOfPosition = `order_id = ? AND NOT received AND part_id IN
	(SELECT id FROM set_parts WHERE part_num || ':' || color_id = ?)`

// ReceivePositions books pieces that have arrived on the sets they were
// ordered for.
func (s *Store) ReceivePositions(ctx context.Context, orderID int64, keys []string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, key := range keys {
			if _, err := tx.ExecContext(ctx, `UPDATE part_counts SET found = min(found + i.quantity,
				(SELECT quantity FROM set_parts WHERE id = part_counts.part_id))
				FROM (SELECT set_id, part_id, sum(quantity) AS quantity FROM order_items
					WHERE `+itemOfPosition+` GROUP BY set_id, part_id) i
				WHERE part_counts.set_id = i.set_id AND part_counts.part_id = i.part_id`, orderID, key); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE order_items SET received = 1 WHERE "+itemOfPosition, orderID, key); err != nil {
				return err
			}
		}
		return nil
	})
}

// RemovePositions takes positions out of an order, they are needed again. With
// unavailable they will not be ordered at LEGO any more.
func (s *Store) RemovePositions(ctx context.Context, orderID int64, keys []string, unavailable bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, key := range keys {
			if unavailable {
				if _, err := tx.ExecContext(ctx, `INSERT INTO unavailable_parts (part_num, color_id)
					SELECT DISTINCT p.part_num, p.color_id FROM order_items i JOIN set_parts p ON p.id = i.part_id
					WHERE i.order_id = ? AND NOT i.received AND p.part_num || ':' || p.color_id = ?
					ON CONFLICT DO NOTHING`, orderID, key); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM order_items WHERE "+itemOfPosition, orderID, key); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteOrder deletes an order. What has not arrived is needed again.
func (s *Store) DeleteOrder(ctx context.Context, id int64) error {
	return changed(s.db.ExecContext(ctx, "DELETE FROM orders WHERE id = ?", id))
}

// ForgetUnavailable lets LEGO be tried again for all parts.
func (s *Store) ForgetUnavailable(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM unavailable_parts")
	return err
}

// Elements returns the LEGO numbers of parts by position key. If there are
// several, the highest is the newest and most likely still sold.
func (c *Catalog) Elements() (map[string]string, error) {
	elements := map[string]string{}
	err := c.readCSV("elements", []string{"element_id", "part_num", "color_id"}, func(r []string) error {
		key := r[1] + ":" + r[2]
		if old := elements[key]; len(r[0]) > len(old) || len(r[0]) == len(old) && r[0] > old {
			elements[key] = r[0]
		}
		return nil
	})
	return elements, err
}

// Handlers

func (s *server) elements() (map[string]string, error) {
	elements, err := s.catalog.Elements()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, userError{http.StatusServiceUnavailable, "Der Katalog wird gerade geladen. Versuche es in einer Minute nochmals."}
	}
	return elements, err
}

type orderSet struct {
	ID       int64
	Name     string
	Pieces   int
	Selected bool
}

type orderData struct {
	Sets            []orderSet
	LEGO, BrickLink []Position
	Unavailable     bool // some parts are known to be unavailable at LEGO
}

func formSets(r *http.Request) ([]int64, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	var ids []int64
	for _, v := range r.Form["set"] {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, badRequest("Ungültige Auswahl.")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *server) planOrder(w http.ResponseWriter, r *http.Request, u *User) error {
	selected, err := formSets(r)
	if err != nil {
		return err
	}
	list, err := needs(r.Context(), s.store.db)
	if err != nil {
		return err
	}
	elements, err := s.elements()
	if err != nil {
		return err
	}
	var d orderData
	for _, n := range list {
		i := slices.IndexFunc(d.Sets, func(o orderSet) bool { return o.ID == n.SetID })
		if i < 0 {
			d.Sets = append(d.Sets, orderSet{ID: n.SetID, Name: n.SetName, Selected: len(selected) == 0 || slices.Contains(selected, n.SetID)})
			i = len(d.Sets) - 1
		}
		d.Sets[i].Pieces += n.Quantity
		d.Unavailable = d.Unavailable || n.Unavailable
		if !d.Sets[i].Selected {
			continue
		}
		p := n.Position
		p.Quantity, p.Element = n.Quantity, elements[p.Key()]
		if n.supplier(elements) == supplierLEGO {
			d.LEGO = addUp(d.LEGO, p, n.SetName)
		} else {
			d.BrickLink = addUp(d.BrickLink, p, n.SetName)
		}
	}
	slices.SortFunc(d.Sets, func(a, b orderSet) int { return strings.Compare(a.Name, b.Name) })
	return s.render(w, u, http.StatusOK, "plan", "Bestellen", d)
}

func (s *server) addOrder(w http.ResponseWriter, r *http.Request, _ *User) error {
	supplier, err := formOption(r, "supplier", suppliers)
	if err != nil {
		return err
	}
	sets, err := formSets(r)
	if err != nil {
		return err
	}
	elements, err := s.elements()
	if err != nil {
		return err
	}
	o, err := s.store.AddOrder(r.Context(), supplier, sets, elements)
	if errors.Is(err, errNotFound) {
		return badRequest("Für diese Auswahl gibt es nichts zu bestellen.")
	}
	if err != nil {
		return err
	}
	return redirect(w, r, o.URL())
}

func (s *server) forgetUnavailable(w http.ResponseWriter, r *http.Request, _ *User) error {
	if err := s.store.ForgetUnavailable(r.Context()); err != nil {
		return err
	}
	return redirect(w, r, "/order")
}

func (s *server) listOrders(w http.ResponseWriter, r *http.Request, u *User) error {
	orders, err := s.store.Orders(r.Context())
	if err != nil {
		return err
	}
	return s.render(w, u, http.StatusOK, "orders", "Bestellungen", orders)
}

type orderPage struct {
	Order          Order
	Open, Received []Position
	Lists          []int      // numbers of the CSV files for LEGO
	Manual         []Position // to be searched by hand at BrickLink
}

func (s *server) orderPage(r *http.Request) (d orderPage, err error) {
	id, err := pathID(r)
	if err != nil {
		return d, err
	}
	var positions []Position
	if d.Order, positions, err = s.store.Order(r.Context(), id); err != nil {
		return d, err
	}
	for _, p := range positions {
		if p.Received {
			d.Received = append(d.Received, p)
			continue
		}
		d.Open = append(d.Open, p)
		if d.Order.Supplier == supplierLEGO && !slices.Contains(d.Lists, p.List) {
			d.Lists = append(d.Lists, p.List)
		}
		if d.Order.Supplier == supplierBrickLink && !p.OnBrickLink() {
			d.Manual = append(d.Manual, p)
		}
	}
	slices.Sort(d.Lists)
	return d, nil
}

func (s *server) showOrder(w http.ResponseWriter, r *http.Request, u *User) error {
	d, err := s.orderPage(r)
	if err != nil {
		return err
	}
	title := "Bestellung " + strconv.FormatInt(d.Order.ID, 10) + ": " + label(suppliers, d.Order.Supplier)
	return s.render(w, u, http.StatusOK, "order", title, d)
}

func attachment(w http.ResponseWriter, contentType, name string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
}

// legoList writes one file for the list upload of Pick a Brick.
func (s *server) legoList(w http.ResponseWriter, r *http.Request, _ *User) error {
	d, err := s.orderPage(r)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(r.PathValue("list"))
	if err != nil || !slices.Contains(d.Lists, n) {
		return errNotFound
	}
	attachment(w, "text/csv; charset=utf-8", fmt.Sprintf("lego-%d-%d.csv", d.Order.ID, n))
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	_ = cw.Write([]string{"elementId", "quantity"})
	for _, p := range d.Open {
		if p.List == n {
			_ = cw.Write([]string{p.Element, strconv.Itoa(p.Quantity)})
		}
	}
	cw.Flush()
	return nil // the client may be gone
}

// brickLinkList writes a wanted list. OnBrickLink allows only digits, so there is nothing to escape.
func (s *server) brickLinkList(w http.ResponseWriter, r *http.Request, _ *User) error {
	d, err := s.orderPage(r)
	if err != nil {
		return err
	}
	if d.Order.Supplier != supplierBrickLink {
		return errNotFound
	}
	attachment(w, "application/xml", fmt.Sprintf("bricklink-%d.xml", d.Order.ID))
	var b strings.Builder
	b.WriteString("<INVENTORY>\n")
	for _, p := range d.Open {
		if p.OnBrickLink() {
			fmt.Fprintf(&b, "<ITEM><ITEMTYPE>P</ITEMTYPE><ITEMID>%s</ITEMID><COLOR>%d</COLOR><MINQTY>%d</MINQTY></ITEM>\n",
				p.PartNum, brickLinkColors[p.Color], p.Quantity)
		}
	}
	b.WriteString("</INVENTORY>\n")
	_, _ = io.WriteString(w, b.String()) // the client may be gone
	return nil
}

func (s *server) updateOrder(w http.ResponseWriter, r *http.Request, _ *User) error {
	d, err := s.orderPage(r)
	if err != nil {
		return err
	}
	keys := r.PostForm["position"]
	action := r.FormValue("action")
	if action == "all" {
		for _, p := range d.Open {
			keys = append(keys, p.Key())
		}
	}
	if len(keys) == 0 {
		return badRequest("Wähle zuerst Teile aus.")
	}
	switch action {
	case "all", "received":
		err = s.store.ReceivePositions(r.Context(), d.Order.ID, keys)
	case "remove":
		err = s.store.RemovePositions(r.Context(), d.Order.ID, keys, d.Order.Supplier == supplierLEGO)
	default:
		err = badRequest("Ungültige Auswahl.")
	}
	if err != nil {
		return err
	}
	return redirect(w, r, d.Order.URL())
}

// readUnavailable reads the list of refused parts that Pick a Brick offers
// after an upload, and drops them from the order.
func (s *server) readUnavailable(w http.ResponseWriter, r *http.Request, _ *User) error {
	d, err := s.orderPage(r)
	if err != nil {
		return err
	}
	if d.Order.Supplier != supplierLEGO {
		return errNotFound
	}
	form, err := r.MultipartReader()
	if err != nil {
		return badRequest("Das Formular ist unvollständig.")
	}
	part, err := form.NextPart()
	if err != nil || part.FormName() != "file" {
		return badRequest("Wähle die CSV-Datei von LEGO.")
	}
	limited := &io.LimitedReader{R: part, N: maxUnavailable}
	records, err := csv.NewReader(limited).ReadAll()
	if err != nil || limited.N == 0 || len(records) == 0 {
		return badRequest("Das ist keine lesbare CSV-Datei.")
	}
	// The own list for the upload has no error column. Reading it by mistake
	// must not drop the whole order.
	element := slices.IndexFunc(records[0], func(h string) bool { return strings.Trim(h, "\ufeff ") == "elementId" })
	if element < 0 || !slices.Contains(records[0], "error") {
		return badRequest("Das ist nicht die Datei mit den nicht verfügbaren Teilen von LEGO.")
	}
	refused := map[string]bool{}
	for _, rec := range records[1:] {
		refused[strings.TrimSpace(rec[element])] = true
	}
	var keys []string
	for _, p := range d.Open {
		if refused[p.Element] {
			keys = append(keys, p.Key())
		}
	}
	if len(keys) == 0 {
		return badRequest("Keines der Teile in der Datei gehört zu dieser Bestellung.")
	}
	if err := s.store.RemovePositions(r.Context(), d.Order.ID, keys, true); err != nil {
		return err
	}
	return redirect(w, r, d.Order.URL())
}

func (s *server) deleteOrder(w http.ResponseWriter, r *http.Request, _ *User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.store.DeleteOrder(r.Context(), id); err != nil {
		return err
	}
	return redirect(w, r, "/orders")
}
