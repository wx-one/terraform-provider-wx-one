// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func isNotFoundError(err error) bool {
	var list gqlerror.List
	if !errors.As(err, &list) {
		return false
	}

	var gqlerr *gqlerror.Error
	if !list.As(&gqlerr) {
		return false
	}

	code, _ := gqlerr.Extensions["code"].(string)
	return code == "NOT_FOUND"
}

// noContentError describes an answer without an object. The API reports some
// refusals only in the code and err fields of the answer, not as a GraphQL
// error.
func noContentError(code int, err *string) error {
	if err != nil && *err != "" {
		return fmt.Errorf("the API answered with code %d: %s", code, *err)
	}
	return fmt.Errorf("the API answered with code %d and no content", code)
}

// importByID reads an import ID of the form 'id:projectId' into the state.
func importByID(ctx context.Context, idAttribute string, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	idParts := strings.Split(req.ID, ":")

	if len(idParts) != 2 || idParts[0] == "" || idParts[1] == "" {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected format 'id:projectId', got '%s'", req.ID),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(idAttribute), idParts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), idParts[1])...)
}
