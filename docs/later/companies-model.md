# Later: companies, billing and several customers on one deployment

Status: **parked, 9 Dec 2026.** Discussed, then deferred. Not part of `docs/next-features-plan.md`.

## The idea

- Several paying customers share one deployment.
- Every project is billed to the person or company that pays for it.
- People that customer adds to a project can't create projects of their own unless they pay too.

## Proposed model

| Thing | What it is | Belongs to |
|---|---|---|
| **Person** | One login (email and password), the same everywhere. | Nobody. A person is never "in" a company. |
| **Company** | The paying customer, with one **billing owner**. | Created by a superadmin. |
| **Project** | One job. | Exactly one company, which pays for it. |

Projects belong to companies; people do not. A person reaches a company only through the projects they are invited to. So an electrician who works for two builders has one login, sees both builders' projects, and neither builder sees the other's.

Roles come in two layers.
- **Company role:** billing owner, or company admin (for example an office manager). Only these people create projects, and each project is billed to their company.
- **Project role:** primary owner, co-owner, manager, editor or viewer, unchanged.
- **Superadmin:** the developers, across every company.

What each portal shows:

| | Company admin portal | System portal (superadmin) |
|---|---|---|
| Projects | All of the company's projects, even ones they aren't in | All companies |
| People | Everyone in the company's projects | Everyone |
| Audit log | The company's projects only | Everything |
| Billing | Their own company | Create a company, assign the payer, suspend |

## Positions taken in the discussion

1. **Company admins don't control logins.** One person can work for several companies, so only superadmins disable logins. Passwords change only through the reset email.
2. **Company admins can see and fix every project their company pays for.** If a project's primary owner leaves, the company admin reassigns it.
3. **Not paying means read-only, not deleted.** This reuses the archived-project mechanism.
4. **No payment integration in the pilot.** Billing is invoiced by hand, and a superadmin switches the status. Razorpay or Stripe comes later.
5. **Moving existing data:**
   - Everything existing goes into one company.
   - Current admins become that company's admins.
   - Superadmins stay superadmins.

## Questions still open

1. What is billed: each project, each active project, each person, or a flat fee per company? The leaning was each active project, so archived projects are free.
2. Can the billing owner add other company admins?
3. Can company admins see projects of their company that they aren't members of? The leaning was yes.
4. What is it called: "Company", "Organisation", or something else?

## When to pick this up

When a second paying customer has to share the deployment. Until then, a platform **admin** is the paying customer, and the project-scoped admin portal in the main plan (stream E) covers what they need.
