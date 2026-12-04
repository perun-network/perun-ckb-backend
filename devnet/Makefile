.PHONY: dev

dev:
	go run ../cmd/get_address.go
	tmuxp load -d ./devnet-session.yaml
	@echo "Waiting for the local devnet to start..."
	@sleep 60
	go run ../cmd/fund_sudt.go
	tmux a -t devnet

# Run after the existing devnet has been deployed with PERUN_XUDT_TESTS=1.
.PHONY: test-xudt
test-xudt:
	cd .. && go test -tags xudt_integration ./client -run '^TestXUDT' -count=1 -timeout 15m

# Use the xUDT devnet and a local Hardhat node on port 8545 with chain ID 1337.
.PHONY: test-xudt-eth
test-xudt-eth:
	@set -eu; \
		cd ..; \
		test_dir=$$(mktemp -d); \
		trap 'rm -rf "$$test_dir"' EXIT; \
		cp go.mod "$$test_dir/acceptance.mod"; \
		cp go.sum "$$test_dir/acceptance.sum"; \
		go mod edit -modfile="$$test_dir/acceptance.mod" \
			-require=github.com/perun-network/perun-eth-backend@v0.6.1-0.20251105111134-b1a83fe801db \
			-require=perun.network/go-perun@v0.13.1-0.20251022092243-2a0c6c36657c; \
		go test -mod=mod -modfile="$$test_dir/acceptance.mod" -tags xudt_integration,xudt_eth_integration \
			./client -run '^TestXUDTEthLifecycle$$' -v -count=1 -timeout 7m
