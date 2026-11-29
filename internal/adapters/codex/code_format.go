package codex

// Fixed instruction hashes are native format facts, not task or asset input.
// The private profile seam lets unit tests use a complete synthetic graph
// without distributing bundled native instruction prose. Production always
// selects fixedCodeFormat; no request/config can supply these hashes.
type codeFormat struct{ Base, HostSkills, SkillInstructions, Permissions string }

func fixedCodeFormat() codeFormat {
	return codeFormat{
		Base:              "2351631dfc5644dc5a45eaaca4139475bd02810ee6cb792d058b551559b3242e",
		HostSkills:        "9bb7a2ef580e3a56647f198d7169689db746c538029ef1cdc71b57bca65ffc70",
		SkillInstructions: "65cfe81e9578a74b748b34c310f0393ccb38e0a197670f7e1e74f2af12fc1d7b",
		Permissions:       "681b5ba580483b28751dbafd95e30f80ebb6ab9cc2d3ca4462f0f187d0784070",
	}
}
