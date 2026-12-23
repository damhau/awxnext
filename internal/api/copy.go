package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Omitted names what a copy leaves out because the user may not use it, by
// kind: templates, credentials, inventories, instance_groups, labels.
type Omitted map[string][]string

func (o Omitted) Add(kind, name string) {
	for _, n := range o[kind] {
		if n == name {
			return
		}
	}
	o[kind] = append(o[kind], name)
}

// CopyLinks associates with dst, through the sublist of res named name, the
// objects src has there and the user may attach; the others go to omitted.
// Without a dst it only finds those.
func CopyLinks(c *Ctx, res *Resource, name string, src, dst int64, omitted Omitted) error {
	var s *SubList
	for _, x := range res.SubLists {
		if x.Name == name {
			s = x
		}
	}
	if s == nil || s.Associate == nil {
		return fmt.Errorf("%s has no associable %s", res.Name, name)
	}
	target := registry[s.Target]
	q := &query{}
	order := "t.id"
	if s.Order != nil {
		order = s.Order(src)
	}
	rows, err := c.DB().Query(c, "SELECT t.id FROM "+target.Table+" t WHERE "+s.Filter(q.arg, src)+" ORDER BY "+order, q.args...)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		child, err := Get(c, target, id)
		if err != nil {
			return err
		}
		ok, err := CanView(c, target, id)
		if ok && err == nil {
			ok, err = canUseChild(c, s, target, child)
		}
		if err != nil {
			return err
		}
		if !ok {
			omitted.Add(target.Name, fmt.Sprint(child["name"]))
			continue
		}
		if dst != 0 {
			if err := s.Associate(c, dst, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// handleCopy implements /copy/ for copyable resources.
func (a *App) handleCopy(c *Ctx, w http.ResponseWriter, r *http.Request, res *Resource, obj Obj) {
	switch r.Method {
	case "GET":
		omitted := Omitted{}
		can, err := canCopy(c, res, obj)
		if err == nil && can {
			err = copyRelations(c, res, obj, nil, omitted)
		}
		if err != nil {
			writeError(w, err)
			return
		}
		out := Obj{"can_copy": can, "can_copy_without_user_input": can && len(omitted) == 0}
		for _, kind := range []string{"templates", "credentials", "inventories", "instance_groups", "labels"} {
			names := omitted[kind]
			if names == nil {
				names = []string{}
			}
			out[kind+"_unable_to_copy"] = names
		}
		writeJSON(w, 200, out)
	case "POST":
		data, err := ReadBody(r)
		if err != nil {
			writeError(w, err)
			return
		}
		name, _ := data["name"].(string)
		if strings.TrimSpace(name) == "" {
			writeError(w, FieldError("name", "This field is required."))
			return
		}
		created, err := Copy(c, res, obj, name)
		if err != nil {
			writeError(w, err)
			return
		}
		out, err := SerializeOne(c, res, created)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 201, out)
	default:
		writeError(w, Detail(405, fmt.Sprintf("Method %q not allowed.", r.Method)))
	}
}

// canCopy reports whether the user may change obj and create one like it.
func canCopy(c *Ctx, res *Resource, obj Obj) (bool, error) {
	ok, err := HasPerm(c, res, obj, "change")
	if err != nil || !ok {
		return false, err
	}
	err = checkAdd(c, res, copyFields(res, obj))
	var refused *Error
	if errors.As(err, &refused) {
		return false, nil
	}
	return err == nil, err
}

func copyRelations(c *Ctx, res *Resource, src, dst Obj, omitted Omitted) error {
	if res.CopyRelations == nil {
		return nil
	}
	return res.CopyRelations(c, src, dst, omitted)
}

// copyFields is what a copy of obj is created from: its fields but the
// read-only ones and its secrets.
func copyFields(res *Resource, obj Obj) Obj {
	data := Obj{}
	for _, f := range res.Fields {
		if f.ReadOnly || f.Type == TSecret {
			continue
		}
		v := obj[f.Name]
		if t, ok := v.(time.Time); ok {
			v = FormatTime(t)
		}
		data[f.Name] = v
	}
	return data
}

// Copy makes a copy of obj named name, in a transaction: its fields, its
// secrets as stored, then the relations the user may give it. It takes
// change on obj, since the user administers the copy, secrets included.
func Copy(c *Ctx, res *Resource, obj Obj, name string) (Obj, error) {
	if ok, err := HasPerm(c, res, obj, "change"); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrForbidden
	}
	data := copyFields(res, obj)
	data["name"] = name
	var created Obj
	err := c.WithSealed(obj).WithTx(func(c *Ctx) error {
		vals, err := Validate(c, res, data, true, nil)
		if err != nil {
			return err
		}
		// Secrets are copied as stored (already encrypted).
		for _, f := range res.Fields {
			if f.Type == TSecret {
				vals[f.Name] = obj[f.Name]
			}
		}
		created, err = Insert(c, res, vals)
		if err != nil {
			return err
		}
		return copyRelations(c, res, obj, created, Omitted{})
	})
	return created, err
}
