db.createUser({
  user: 'openim',
  pwd: process.env.OPENIM_MONGO_PASSWORD,
  roles: [{ role: 'readWrite', db: db.getName() }],
});
