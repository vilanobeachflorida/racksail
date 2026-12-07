-- cPanel mysql backup
GRANT USAGE ON *.* TO 'acme'@'localhost' IDENTIFIED BY PASSWORD '*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4';
GRANT ALL PRIVILEGES ON `acme\_wp`.* TO 'acme'@'localhost';
GRANT ALL PRIVILEGES ON `acme\_shop`.* TO 'acme'@'localhost';
GRANT USAGE ON *.* TO 'acme_wp'@'localhost' IDENTIFIED BY PASSWORD '*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7';
GRANT ALL PRIVILEGES ON `acme\_wp`.* TO 'acme_wp'@'localhost';
GRANT USAGE ON *.* TO 'acme_wp'@'%' IDENTIFIED BY PASSWORD '*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7';
GRANT ALL PRIVILEGES ON `acme\_wp`.* TO 'acme_wp'@'%';
CREATE USER 'acme_shop'@'localhost' IDENTIFIED WITH 'mysql_native_password' AS '*85D2306085AEF16F9749D85E6EEF83447459765A';
GRANT SELECT, INSERT, UPDATE, DELETE ON `acme\_shop`.* TO 'acme_shop'@'localhost';
GRANT SELECT ON `acme\_%`.* TO 'acme_shop'@'localhost';
GRANT SELECT ON `acme_shop`.`orders` TO 'acme_shop'@'localhost';
GRANT USAGE ON *.* TO 'wordpress'@'localhost' IDENTIFIED BY PASSWORD '*9B500343BC52E2911172EB52AE5CF4847604C6E5';
GRANT SELECT ON `acme\_wp`.* TO 'wordpress'@'localhost';
