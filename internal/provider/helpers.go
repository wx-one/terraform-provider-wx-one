// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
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

// clientResource is the part that resources have in common.
type clientResource struct {
	wxOneClients *WxOneClients
}

// Configure adds the provider configured client to the resource.
func (r *clientResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	// Terraform calls this once before the provider is configured
	if req.ProviderData == nil {
		return
	}

	clients, ok := req.ProviderData.(*WxOneClients)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *WxOneClients, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}
	r.wxOneClients = clients
}

// importParts reads an import ID of several values with a colon between them
// into the attributes of the same order.
func importParts(ctx context.Context, format string, attributes []string, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")
	if len(parts) != len(attributes) || slices.Contains(parts, "") {
		resp.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected format '%s', got '%s'", format, req.ID),
		)
		return
	}
	for i, attribute := range attributes {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attribute), parts[i])...)
	}
}

// refused turns an answer that is no success into an error. The API reports
// most refusals as a GraphQL error, but some only in the answer.
func refused(err error, code int, message *string) error {
	if err != nil {
		return err
	}
	if code >= 400 {
		return noContentError(code, message)
	}
	return nil
}

// keyedLocks lets one change at a time through for each key. Terraform
// changes several resources at once, and the API refuses part of them when
// they belong to the same zone or instance.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// lock waits for its turn and returns the function that ends it.
func (l *keyedLocks) lock(key string) func() {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*sync.Mutex{}
	}
	if l.locks[key] == nil {
		l.locks[key] = &sync.Mutex{}
	}
	lock := l.locks[key]
	l.mu.Unlock()

	lock.Lock()
	return lock.Unlock
}

// waitTimes say how often and how long to wait for the API.
type waitTimes struct {
	every, atMost time.Duration
}

// variables, so that tests need not wait
var (
	volumeGrowth   = waitTimes{every: 5 * time.Second, atMost: 15 * time.Minute}
	instanceUpdate = waitTimes{every: 5 * time.Second, atMost: 5 * time.Minute}
)

// repeat calls do until it is done or fails, and reports whether it was done
// in time.
func (w waitTimes) repeat(ctx context.Context, do func() (done bool, err error)) (bool, error) {
	deadline := time.Now().Add(w.atMost)
	for {
		done, err := do()
		if done || err != nil {
			return done, err
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(w.every):
		}
	}
}

// onInstance changes something on an instance: one change at a time, and
// again when the API is still busy with an earlier one.
func (c *WxOneClients) onInstance(ctx context.Context, instanceID string, change func() error) error {
	defer c.locks.lock(instanceID)()

	var busy error
	_, err := instanceUpdate.repeat(ctx, func() (bool, error) {
		busy = change()
		if busy != nil && strings.Contains(busy.Error(), "updating state") {
			return false, nil
		}
		return true, busy
	})
	if err != nil {
		return err
	}
	return busy
}

// replaceString marks an attribute that can not change in place.
func replaceString() []planmodifier.String {
	return []planmodifier.String{stringplanmodifier.RequiresReplace()}
}

// computedID is the ID that the API gives a resource.
func computedID(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Description:   description,
		Computed:      true,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}
