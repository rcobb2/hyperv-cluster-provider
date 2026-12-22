BINARY := terraform-provider-hyperv
BIN_DIR := $(CURDIR)/bin

.PHONY: default build vet test testacc install-dev release-snapshot mirror
default: test

build:
	go build -o $(BIN_DIR)/$(BINARY) .

vet:
	go vet ./...

# Unit tests only (acceptance tests are skipped without TF_ACC).
test:
	go test ./...

# Upstream acceptance tests; need a real Hyper-V host.
testacc:
	TF_ACC=1 go test ./... -v $(TESTARGS) -timeout 120m

# Builds into ./bin and prints the ~/.terraformrc dev_overrides snippet.
# It does NOT write ~/.terraformrc.
install-dev: build
	@echo ""
	@echo "Add this to ~/.terraformrc (then skip 'terraform init' for this provider):"
	@echo ""
	@echo 'provider_installation {'
	@echo '  dev_overrides {'
	@echo '    "registry.terraform.io/rcobb2/hyperv" = "$(BIN_DIR)"'
	@echo '  }'
	@echo '  direct {}'
	@echo '}'

# Local release build (all platforms) into ./dist, without publishing.
release-snapshot:
	goreleaser release --snapshot --clean

# Adds the zips in ./dist to the provider mirror in $(MIRROR) (default ./mirror).
MIRROR ?= $(CURDIR)/mirror
mirror:
	go run ./cmd/mkmirror -dist dist -out $(MIRROR)
