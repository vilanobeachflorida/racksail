-- MariaDB dump 10.19  Distrib 10.4.31-MariaDB, for Linux (x86_64)
--
-- Host: localhost    Database: bluebird_site

CREATE TABLE `pages` (
  `id` int(11) NOT NULL AUTO_INCREMENT,
  `title` varchar(200) NOT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO `pages` VALUES (1,'Hello');
