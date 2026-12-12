.DEFAULT_GOAL := ai-check

.PHONY: ai-setup ai-check

ai-setup:
	bash scripts/ai-setup.sh

ai-check:
	python3 -B scripts/ai-check.py
