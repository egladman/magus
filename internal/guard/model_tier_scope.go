package guard

// denyRuleModelTierScope judges a fork whose scope its model tier's context cap may not
// hold. Only `magus job fork` judges it, through [RuleSetting]: it advises by default and
// refuses only under a deny setting.
const denyRuleModelTierScope denyRuleName = "model-tier-scope"
