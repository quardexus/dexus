# Dexus API Gateway Makefile

# Variables
BINARY_NAME=dexus
MAIN_PATH=./cmd/dexus
BUILD_DIR=./build
GO_FILES=$(shell find . -name "*.go" -type f)
COVERAGE_PKGS=$(shell go list ./... | grep -v -E '/tests|/cmd/dexus' | paste -sd, -)

# Default targets
.PHONY: help build build-all test test-coverage test-race clean run install lint fmt vet check dev install-tools

# Help
help: ## Show command help
	@echo "Available commands:"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-15s\033[0m %s\n", $$1, $$2}'

# Build
build: ## Build executable file
	@echo "🔨 Building Dexus..."
	@mkdir -p $(BUILD_DIR)
	@go build -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PATH)
	@echo "✅ Build completed: $(BUILD_DIR)/$(BINARY_NAME)"

# Cross-platform build
build-all: ## Build for all supported platforms
	@echo "🔨 Building for all platforms..."
	@mkdir -p $(BUILD_DIR)
	@GOOS=windows GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-windows-amd64.exe $(MAIN_PATH)
	@GOOS=linux GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-linux-amd64 $(MAIN_PATH)
	@GOOS=darwin GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-amd64 $(MAIN_PATH)
	@GOOS=darwin GOARCH=arm64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-arm64 $(MAIN_PATH)
	@echo "✅ Cross-platform build completed"

# Testing
test: ## Run all tests
	@echo "🧪 Running all tests..."
	@go test -v ./...

test-coverage: ## Run tests with code coverage and generate reports
	@echo "🧪 Running tests with coverage analysis..."
	@go test -v -race -coverprofile=coverage.out -covermode=atomic -coverpkg=$(COVERAGE_PKGS) ./...
	@go tool cover -html=coverage.out -o coverage.html
	@gocover-cobertura < coverage.out > coverage.xml
	@echo "📊 Coverage reports generated: coverage.html, coverage.xml"
	@go tool cover -func=coverage.out

test-race: ## Run tests with race condition detection
	@echo "🏃 Running tests with race condition detection..."
	@go test -race ./...

# Running
run: ## Run application in development mode
	@echo "🚀 Starting Dexus in development mode..."
	@go run $(MAIN_PATH)

# Dependency installation
install: ## Install dependencies
	@echo "📦 Installing dependencies..."
	@go mod download
	@go mod tidy

# Linting and formatting
lint: ## Run linter (requires golangci-lint)
	@echo "🔍 Running linter..."
	@golangci-lint run

fmt: ## Format code
	@echo "🎨 Formatting code..."
	@go fmt ./...

vet: ## Run go vet
	@echo "🔍 Code analysis (go vet)..."
	@go vet ./...

# Cleanup
clean: ## Clean build artifacts
	@echo "🧹 Cleaning up..."
	@rm -rf $(BUILD_DIR)
	@rm -f coverage.out coverage.html coverage.xml
	@echo "✅ Cleanup completed"

# Full check (complete verification before commit)
check: fmt vet lint test ## Full code check (formatting + linting + tests)
	@echo "✅ All checks passed successfully!"

# Quick build and run
dev: build run ## Build and run (for development)

# Install development tools
install-tools: ## Install development tools
	@echo "🛠️ Installing development tools..."
	@go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	@go install github.com/boumenot/gocover-cobertura@latest
	@echo "✅ Tools installed"
