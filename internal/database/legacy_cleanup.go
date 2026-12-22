package database

// Legacy databases are never reset at runtime. Historical versions accepted
// LEGACY_MONGODB_DB_NAME and revoked invites and cleared whole collections.
// An operator must separately review any future migration and backup plan.
