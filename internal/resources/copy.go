package resources

import (
	"errors"

	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/crypto"
)

func copyLinks(c *Ctx, resName string, src, dst Obj, omitted api.Omitted, subs ...string) error {
	srcID, _ := api.ID(src["id"])
	dstID, _ := api.ID(dst["id"])
	for _, name := range subs {
		if err := api.CopyLinks(c, api.Lookup(resName), name, srcID, dstID, omitted); err != nil {
			return err
		}
	}
	return nil
}

func copyTemplateLinks(c *Ctx, resName string, src, dst Obj, omitted api.Omitted, subs ...string) error {
	if err := copyLinks(c, resName, src, dst, omitted, subs...); err != nil || dst == nil {
		return err
	}
	_, err := c.DB().Exec(c, "UPDATE unified_job_templates SET survey_spec = (SELECT survey_spec FROM unified_job_templates WHERE id = $1) WHERE id = $2", src["id"], dst["id"])
	if err != nil {
		return err
	}
	return api.MoveSecrets(c, crypto.At("unified_job_templates", "survey_spec", src["id"]), crypto.At("unified_job_templates", "survey_spec", dst["id"]))
}

// copyInputSources copies the lookups of a credential whose source the user may use.
func copyInputSources(c *Ctx, src, dst Obj, omitted api.Omitted) error {
	ids, err := idList(c, "SELECT DISTINCT source_credential_id FROM credential_input_sources WHERE target_credential_id = $1", src["id"])
	if err != nil {
		return err
	}
	for _, id := range ids {
		ok, err := mayUse(c, "credentials", id, "use", "credentials", omitted)
		if err != nil {
			return err
		}
		if !ok || dst == nil {
			continue
		}
		if _, err := c.DB().Exec(c, `INSERT INTO credential_input_sources (target_credential_id, source_credential_id, input_field_name, metadata, description)
			SELECT $2, source_credential_id, input_field_name, metadata, description FROM credential_input_sources
			WHERE target_credential_id = $1 AND source_credential_id = $3`, src["id"], dst["id"], id); err != nil {
			return err
		}
	}
	return nil
}

// mayUse reports whether the user holds perm on an object, and adds it to
// omitted when they don't.
func mayUse(c *Ctx, resName string, id int64, perm, kind string, omitted api.Omitted) (bool, error) {
	obj, err := api.Get(c, api.Lookup(resName), id)
	if err != nil {
		return false, err
	}
	ok, err := api.HasPerm(c, api.Lookup(resName), obj, perm)
	if err == nil && !ok {
		omitted.Add(kind, str(obj["name"]))
	}
	return ok, err
}

// copyWorkflow copies the labels, survey, nodes and edges of a workflow
// template. As in AWX, a node whose template the user can't execute is copied
// without it and its prompts, which keeps the graph, and an inventory,
// credential, instance group or label they can't use is left out of its node.
func copyWorkflow(c *Ctx, src, dst Obj, omitted api.Omitted) error {
	if err := copyTemplateLinks(c, "workflow_job_templates", src, dst, omitted, "labels"); err != nil {
		return err
	}
	old, err := idList(c, "SELECT id FROM workflow_job_template_nodes WHERE workflow_job_template_id = $1 ORDER BY id", src["id"])
	if err != nil {
		return err
	}
	ids := map[int64]int64{}
	for _, id := range old {
		if ids[id], err = copyNode(c, id, dst, omitted); err != nil {
			return err
		}
	}
	if dst == nil {
		return nil
	}
	for from, to := range ids {
		if _, err := c.DB().Exec(c, `INSERT INTO workflow_job_template_node_edges (from_node_id, to_node_id, kind)
			SELECT $2, m.new, e.kind FROM workflow_job_template_node_edges e
			JOIN unnest($3::bigint[], $4::bigint[]) AS m(old, new) ON m.old = e.to_node_id WHERE e.from_node_id = $1`,
			from, to, old, mapped(ids, old)); err != nil {
			return err
		}
	}
	return nil
}

func mapped(m map[int64]int64, keys []int64) []int64 {
	out := make([]int64, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

func copyNode(c *Ctx, id int64, dst Obj, omitted api.Omitted) (int64, error) {
	var ujt, inv *int64
	var typ, name string
	if err := c.DB().QueryRow(c, `SELECT n.unified_job_template_id, n.inventory_id, coalesce(u.type, ''), coalesce(u.name, '')
		FROM workflow_job_template_nodes n LEFT JOIN unified_job_templates u ON u.id = n.unified_job_template_id WHERE n.id = $1`, id).
		Scan(&ujt, &inv, &typ, &name); err != nil {
		return 0, err
	}
	const approval = "workflow_approval_template"
	if ujt != nil && typ != approval {
		ok, err := ujtPerm(c, *ujt, "execute")
		if err != nil && !errors.Is(err, api.ErrNotFound) {
			return 0, err
		}
		if !ok {
			omitted.Add("templates", name)
			if dst == nil {
				return 0, nil
			}
			var nid int64
			err := c.DB().QueryRow(c, `INSERT INTO workflow_job_template_nodes (workflow_job_template_id, identifier,
				all_parents_must_converge, when_expr, loop_expr, loop_var, loop_concurrency)
				SELECT $2, identifier, all_parents_must_converge, when_expr, loop_expr, loop_var, loop_concurrency
				FROM workflow_job_template_nodes WHERE id = $1 RETURNING id`, id, dst["id"]).Scan(&nid)
			return nid, err
		}
	}
	if inv != nil {
		ok, err := mayUse(c, "inventories", *inv, "use", "inventories", omitted)
		if err != nil {
			return 0, err
		}
		if !ok {
			inv = nil
		}
	}
	var nid int64
	if dst != nil {
		if err := c.DB().QueryRow(c, `INSERT INTO workflow_job_template_nodes (workflow_job_template_id, unified_job_template_id, identifier,
			all_parents_must_converge, extra_data, inventory_id, execution_environment_id, scm_branch, job_type, job_tags, skip_tags, "limit",
			diff_mode, verbosity, forks, job_slice_count, timeout, when_expr, loop_expr, loop_var, loop_concurrency)
			SELECT $2, unified_job_template_id, identifier, all_parents_must_converge, extra_data, $3, execution_environment_id,
			scm_branch, job_type, job_tags, skip_tags, "limit", diff_mode, verbosity, forks, job_slice_count, timeout,
			when_expr, loop_expr, loop_var, loop_concurrency
			FROM workflow_job_template_nodes WHERE id = $1 RETURNING id`, id, dst["id"], inv).Scan(&nid); err != nil {
			return 0, err
		}
		if err := api.MoveSecrets(c, crypto.At("workflow_job_template_nodes", "extra_data", id), crypto.At("workflow_job_template_nodes", "extra_data", nid)); err != nil {
			return 0, err
		}
		if typ == approval {
			if err := copyApproval(c, *ujt, nid); err != nil {
				return 0, err
			}
		}
	}
	for _, sub := range []string{"credentials", "labels", "instance_groups"} {
		if err := api.CopyLinks(c, api.Lookup("workflow_job_template_nodes"), sub, id, nid, omitted); err != nil {
			return 0, err
		}
	}
	return nid, nil
}

// copyApproval gives a copied node its own approval template: one belongs to its node.
func copyApproval(c *Ctx, tpl, node int64) error {
	var id int64
	if err := c.DB().QueryRow(c, `INSERT INTO unified_job_templates (type, name, description, timeout, organization_id, status, created_by_id, modified_by_id)
		SELECT type, name, description, timeout, organization_id, 'never updated', $2, $2 FROM unified_job_templates WHERE id = $1 RETURNING id`,
		tpl, nullID(c.User.UserID)).Scan(&id); err != nil {
		return err
	}
	_, err := c.DB().Exec(c, "UPDATE workflow_job_template_nodes SET unified_job_template_id = $2 WHERE id = $1", node, id)
	return err
}
