import Std

-- Integer scores are exact for the small experiments in TestAutoResearch.
def gain (maximize : Bool) (before candidate : Int) : Int :=
  if maximize then candidate - before else before - candidate

def accept (maximize : Bool) (before candidate threshold : Int) : Bool :=
  decide (0 < gain maximize before candidate ∧ threshold ≤ gain maximize before candidate)

def validStep (maximize : Bool) (before candidate threshold : Int)
    (kept : Bool) (after : Int) : Bool :=
  kept == accept maximize before candidate threshold &&
    after == (if kept then candidate else before)

theorem best_never_regresses (maximize kept : Bool) (before candidate threshold after : Int)
    (h : validStep maximize before candidate threshold kept after = true) :
    0 ≤ gain maximize before after := by
  cases maximize <;> cases kept <;> simp [validStep, accept, gain] at h ⊢ <;> omega

-- TestAutoResearch appends a closed theorem for each observed transition.
