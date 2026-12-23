package quackjs

type compilationBudget struct {
	work   int
	syntax int
}

func (b *compilationBudget) step() {
	if b.work >= 2_000_000 {
		unsupported("Compilation work limit exceeded")
	}
	b.work++
}

func (b *compilationBudget) reserveSyntax(tokens int) {
	if tokens > 500_000-b.syntax {
		unsupported("Compilation allocation limit exceeded")
	}
	b.syntax += tokens
}

type depthEntry struct {
	node  syntaxNode
	depth int
}

// validateDepth enforces AST node and depth limits iteratively so left-associative
// chains that do not consume parser recursion still stay bounded.
func validateDepth(root exprNode, budget *compilationBudget) {
	if budget == nil {
		budget = &compilationBudget{}
	}
	pending := []depthEntry{{node: root, depth: 0}}
	nodes := 0
	for len(pending) > 0 {
		last := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		budget.step()
		nodes++
		if nodes > 150_000 {
			unsupported("Syntax tree node limit exceeded")
		}
		if last.depth > 128 {
			unsupported("Syntax tree depth limit exceeded")
		}
		nextDepth := last.depth + 1
		syntaxChildren(last.node, func(child syntaxNode) {
			pending = append(pending, depthEntry{node: child, depth: nextDepth})
		})
	}
}
