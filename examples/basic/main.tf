terraform {
  required_providers {
    git = {
      source  = "tonypottera24/git"
      version = "0.1.0-dev"
    }
  }

  state_store "git_branch" {
    provider "git" {}
    branch = "state/demo"
  }
}

resource "terraform_data" "example" {
  input = "hello from Git"
}
