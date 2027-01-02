package main

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/provider"
)

var _ provider.ProviderWithFunctions = gitProvider{}

func (gitProvider) Functions(context.Context) []func() function.Function {
	return []func() function.Function{func() function.Function { return branchRefFunction{} }}
}

type branchRefFunction struct{}

func (branchRefFunction) Metadata(_ context.Context, _ function.MetadataRequest, r *function.MetadataResponse) {
	r.Name = "branch_ref"
}

func (branchRefFunction) Definition(_ context.Context, _ function.DefinitionRequest, r *function.DefinitionResponse) {
	r.Definition = function.Definition{
		Summary: "Validate a short Git branch name and return its full refs/heads/ reference.",
		Parameters: []function.Parameter{
			function.StringParameter{Name: "branch", Description: "A short branch name such as state/network. Names starting with refs/ are rejected."},
		},
		Return: function.StringReturn{},
	}
}

func (branchRefFunction) Run(ctx context.Context, req function.RunRequest, r *function.RunResponse) {
	var name string
	if r.Error = req.Arguments.Get(ctx, &name); r.Error != nil {
		return
	}
	ref, err := branchRef(ctx, name)
	if err != nil {
		r.Error = function.NewArgumentFuncError(0, err.Error())
		return
	}
	r.Error = r.Result.Set(ctx, ref)
}
