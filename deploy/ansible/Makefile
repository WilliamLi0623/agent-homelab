# Thin convenience wrapper around ansible-playbook. Every target only runs the
# commands shown; read docs/deploy/README.md first.
#   make venv collections        prepare the control node
#   make check INVENTORY=inventory/<site>/hosts.yml   dry run (--check --diff)
#   make apply INVENTORY=...     apply site.yml
#   make verify INVENTORY=...    read-only PASS/FAIL table
#   make lint                    syntax check of every playbook and ansible-lint
SHELL := /bin/bash
.SHELLFLAGS := -euo pipefail -c
VENV ?= .venv
PY := $(VENV)/bin/python3
INVENTORY ?= inventory/example/hosts.yml
PLAYBOOKS := site.yml proxmox.yml guests.yml k3s-server.yml build.yml controller.yml \
	worker-image.yml worker-template.yml template-upgrade.yml verify.yml first-task.yml
ANSIBLE_ARGS ?=

.PHONY: venv collections syntax lint check apply verify

venv:
	@python3 -c 'import sys; sys.exit(0 if sys.version_info >= (3, 12) else "make venv: Python 3.12 or newer is required (the pinned ansible-core 2.21.7 needs it); found " + sys.version.split()[0])'
	python3 -m venv $(VENV)
	$(VENV)/bin/pip install --require-virtualenv --require-hashes -r requirements-control.txt

collections:
	mkdir -p .downloads
	$(VENV)/bin/ansible-galaxy collection download --no-deps -r requirements.yml -p .downloads
	cd .downloads && grep -v '^#' ../requirements.lock | sha256sum -c -
	cd .downloads && $(abspath $(VENV))/bin/ansible-galaxy collection install --offline -p ../.collections $$(grep -v "^#" ../requirements.lock | awk "{print \$$2}")

syntax:
	for p in $(PLAYBOOKS); do $(VENV)/bin/ansible-playbook -i $(INVENTORY) --syntax-check $$p; done

lint: syntax
	$(VENV)/bin/ansible-lint --profile production $(PLAYBOOKS)

check:
	$(VENV)/bin/ansible-playbook -i $(INVENTORY) site.yml --check --diff $(ANSIBLE_ARGS)

apply:
	$(VENV)/bin/ansible-playbook -i $(INVENTORY) site.yml $(ANSIBLE_ARGS)

verify:
	$(VENV)/bin/ansible-playbook -i $(INVENTORY) verify.yml $(ANSIBLE_ARGS)
